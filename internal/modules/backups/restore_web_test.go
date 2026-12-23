package backups

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/databases"
)

const webTextsFile = "../../../web/src/modules/backups/restore-texts.json"

// updateWebTexts rewrites the file: go test -run '^TestWebTexts$' ./internal/modules/backups -args -update
var updateWebTexts = flag.Bool("update", false, "rewrite "+webTextsFile)

// webNames gives the instance and the snapshots of the rig the names that they
// have in the web's fixtures.
var webNames = strings.NewReplacer("pg1", "shop-db", "00000000 of 2026-12-06T11:00:00Z", "4f9c2a1b of 2026-12-12T03:40:00Z",
	preRestoreID, "9e7b1c04aa3f5d2286c1f07be94a3d5810b7c6e2f4a98d31705ebc8264fd19a3")

// The boards and the tests of the web show how the restore of a PostgreSQL
// database is planned, refused and ended. This file is where they have the
// words from.
func TestWebTexts(t *testing.T) {
	type refusal struct {
		Type   string               `json:"type"`
		Title  string               `json:"title"`
		Status int                  `json:"status"`
		Detail string               `json:"detail"`
		Code   errcode.Code         `json:"code"`
		Errors []errcode.FieldError `json:"errors,omitempty"`
	}
	type failure struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		// SuperuserNeeded is what the list of snapshots says of the dump then.
		SuperuserNeeded string `json:"superuserNeeded,omitempty"`
	}
	facts := func(change func(f *databases.LoadFacts)) func(r *dbRig) {
		return onPG(func(p *pgFake) { change(&p.facts) })
	}
	plan := func(in RestoreInplaceInput, change ...func(r *dbRig)) []core.DiffLine {
		t.Helper()
		pv, err := newPGRig(t, change...).planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		return pv.Diff
	}
	refused := func(in RestoreInplaceInput, change ...func(r *dbRig)) refusal {
		t.Helper()
		_, err := newPGRig(t, change...).planRestore("inplace", in)
		if err == nil {
			t.Fatalf("the plan of %+v is not refused", in)
		}
		e := errcode.From(err)
		return refusal{Type: "about:blank", Title: e.Code.Title(), Status: e.Code.Status(), Detail: e.Detail, Code: e.Code, Errors: e.Fields}
	}
	failed := func(in RestoreInplaceInput, change ...func(r *dbRig)) failure {
		t.Helper()
		r := newPGRig(t, change...)
		cv, _ := r.failed(in)
		f := failure{Code: cv.Error.Code, Message: cv.Error.Message}
		if err := r.db.Read().QueryRow(`SELECT refused FROM backups_restores WHERE id = ?`, cv.ID).Scan(&f.SuperuserNeeded); err != nil {
			t.Fatal(err)
		}
		return f
	}
	holds := onPG(func(p *pgFake) { p.objects["shop_copy"] = 3 })
	query := func(words, statement string) string {
		return "pg_restore: error: could not execute query: ERROR:  " + words + "\nCommand was: " + statement + ";\n\n\n"
	}

	// The names are as long and as many as a plan or a refusal takes.
	long := func(kind string, i int) string {
		name := fmt.Sprintf("%s_%02d_%s", kind, i, strings.Repeat("segment", 8))
		return name[:min(len(name), 63)]
	}
	manyOwners := func(r *dbRig) {
		var entries, owners []string
		for i := range 40 {
			owners = append(owners, long("tenant", i))
			entries = append(entries, "1259 TABLE public "+long("orders", i)+" "+owners[i])
		}
		for i := range 3000 {
			entries = append(entries, fmt.Sprintf("1259 INDEX public orders_%d_idx %s", i, owners[0]))
		}
		holding(append(entries, "826 DEFAULT ACL public DEFAULT PRIVILEGES FOR TABLES postgres", "826 DEFAULT ACL public DEFAULT PRIVILEGES FOR SEQUENCES postgres")...)(r)
		facts(func(f *databases.LoadFacts) {
			f.Open, f.Bytes, f.Left = 12, 81_340<<20, []string{oldLoader}
			f.Owners, f.Partitions = append(owners, "postgres"), map[string][]string{}
			for i, name := range owners {
				f.Users = append(f.Users, databases.LoadName{Name: name, Plain: true})
				f.Partitions["public "+long("orders", i)] = []string{"public " + long("orders_2026", i)}
			}
		})(r)
		r.hostFree = func(string) uint64 { return 1126 << 20 }
	}
	manyRefused := func(r *dbRig) {
		var entries []string
		for i := range 332 {
			entries = append(entries, "1255 FUNCTION public "+long("function", i)+"("+strings.Repeat("character varying, ", 12)+"integer) postgres")
		}
		holding(entries...)(r)
	}
	manyFailed := func() string {
		text := ""
		for i := range 40 {
			text += query(strings.Repeat("a constraint that this row violates ", 8), "ALTER TABLE ONLY public."+long("orders", i)+" ADD CONSTRAINT "+long("orders", i)+"_fkey FOREIGN KEY ("+long("customer", i)+") REFERENCES public.customers(id)")
		}
		return text + ignored(40)
	}

	shop := []string{"1259 TABLE public orders app", "1259 TABLE public carts web"}
	audit := append(shop[:2:2], "1259 TABLE public audit postgres")
	cut := newPGRig(t, onPG(func(p *pgFake) {
		p.watch = func() (string, []databases.Blocker) { return "77", nil }
		p.load = forever
	}))
	cutOff := cut.cutOff(overShop, func(die func()) {
		cut.inst.pg.set(func(p *pgFake) {
			p.onDo = func(what string) {
				if strings.HasPrefix(what, "load ") {
					die()
				}
			}
		})
	})

	texts := struct {
		Plans    map[string][]core.DiffLine `json:"plans"`
		Refusals map[string]refusal         `json:"refusals"`
		Failures map[string]failure         `json:"failures"`
	}{
		Plans: map[string][]core.DiffLine{
			"inPlace": plan(overShop, holding(append(shop[:2:2], "3079 EXTENSION - pgcrypto ", "826 DEFAULT ACL public DEFAULT PRIVILEGES FOR TABLES postgres",
				"826 DEFAULT ACL public DEFAULT PRIVILEGES FOR SEQUENCES postgres")...), facts(func(f *databases.LoadFacts) {
				f.Extensions, f.Open = append(f.Extensions, "pgcrypto"), 2
				f.Partitions = map[string][]string{"public orders": {"public orders_2026_12"}}
			})),
			"newDatabase": plan(intoCopy),
			"superuser":   plan(asSuperuser(overShop), holding(audit...)),
			"worst":       plan(overShop, manyOwners),
		},
		Refusals: map[string]refusal{
			"superuser": refused(overShop, holding(append(audit[:3:3], "3079 EXTENSION - pg_stat_statements ")...), facts(func(f *databases.LoadFacts) {
				f.Offered = append(f.Offered, databases.LoadName{Name: "pg_stat_statements"})
			})),
			"superuserWorst": refused(overShop, manyRefused),
			"users":          refused(overShop, holding(append(shop[:2:2], "1259 TABLE public reports bi", "1259 TABLE public exports reports")...)),
			"newerRelease":   refused(overShop, onPG(func(p *pgFake) { p.listErr = "pg_restore: error: unsupported version (1.99) in file header\n" })),
		},
		Failures: map[string]failure{
			"superuser":            failed(overShop, onPG(stderr(refusedC))),
			"superuserNewDatabase": failed(intoCopy, onPG(stderr(refusedC+ownerOfC+ignored(2))), holds),
			"asItWas":              failed(overShop, onPG(stderr(strings.ReplaceAll(strings.ReplaceAll(dependsOn, "public.a", "public.orders"), "\nview public.\"N ew\" depends on view public.newer", "")))),
			"newDatabase": failed(intoCopy, onPG(stderr(strings.ReplaceAll(rowRefused, "aa_orders", "orders")+
				query("insert or update on table \"carts\" violates foreign key constraint \"carts_order_id_fkey\"", "ALTER TABLE ONLY public.carts\n    ADD CONSTRAINT carts_order_id_fkey FOREIGN KEY (order_id) REFERENCES public.orders(id)")+ignored(2))), holds),
			"heldUp": failed(overShop, onPG(func(p *pgFake) {
				p.load, p.watch = forever, func() (string, []databases.Blocker) { return "77", []databases.Blocker{{PID: 4711, User: "app"}} }
			})),
			"noRoom": failed(overShop, onPG(func(p *pgFake) {
				p.load, p.watch = forever, func() (string, []databases.Blocker) { return "77", nil }
			}), func(r *dbRig) { r.leaves(4<<30, 511<<20) }),
			"cutOff": {Code: cutOff.Error.Code, Message: cutOff.Error.Message},
			"gained": failed(asSuperuser(overShop), raising("app")),
			"worst":  failed(intoCopy, onPG(stderr(manyFailed())), holds),
		},
	}
	var want bytes.Buffer
	enc := json.NewEncoder(&want)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(texts); err != nil {
		t.Fatal(err)
	}
	made := []byte(webNames.Replace(unnamed(want.String())))
	if *updateWebTexts {
		if err := os.WriteFile(webTextsFile, made, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(webTextsFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, made) {
		t.Error("web/src/modules/backups/restore-texts.json is out of date; run go test -run '^TestWebTexts$' ./internal/modules/backups -args -update")
	}
}
