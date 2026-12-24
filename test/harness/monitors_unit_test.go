//go:build harness

package harness

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	monitorsctl "github.com/darkraise/darkpanel/internal/modules/monitors/controller"
)

// TestMonitorsUnitKinds: the module takes the target of each monitor of the lab, all four kinds are there, and the
// agent checks nothing beside the runner's website that step cut-off leaves reachable. No monitor is about the agent's
// host.
func TestMonitorsUnitKinds(t *testing.T) {
	list := monitorsKinds("agent-id", &monitorsSite{port: "40001"}, &monitorsSite{port: "40002"})
	kinds := map[string]bool{}
	for _, d := range list {
		target, err := check.ParseTarget(d.Kind, d.Target)
		if err != nil {
			t.Errorf("%s: %v", d.Name, err)
			continue
		}
		kinds[d.Kind] = true
		isPeer := slices.ContainsFunc(monitorsPeers, func(p struct{ name, address string }) bool { return p.address == target.Host })
		if d.PlaceID != "" && d.Name != "shop" && !isPeer {
			t.Errorf("the agent checks %s at %s, which step cut-off leaves reachable", d.Name, target.Host)
		}
		if target.Host == agentIPv4 || target.Host == agentIPv6 {
			t.Errorf("%s is about the agent's host", d.Name)
		}
	}
	if len(kinds) != 4 {
		t.Errorf("the monitors are of the kinds %v, want all four", kinds)
	}
	const first, last = "sudo ip route add unreachable 198.18.0.10/32 && ", " && sudo ip route add unreachable 2001:db8:d0::20/128"
	if got := monitorsRoutes("add", " && "); !strings.HasPrefix(got, first) || !strings.HasSuffix(got, last) {
		t.Errorf("the routes are added with %q, want it to begin with %q and to end with %q", got, first, last)
	}
}

// TestMonitorsUnitSite: the website shows the certificate it was given last, also at the same port after a stop.
func TestMonitorsUnitSite(t *testing.T) {
	s := monitorsStartSite(context.Background(), t)
	now := time.Now()
	one, itsCA := monitorsCertificate(t, now.Add(-time.Hour), now.Add(time.Hour))
	other, othersCA := monitorsCertificate(t, now.Add(-time.Hour), now.Add(2*time.Hour))
	ask := func(ca []byte) error {
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(ca)
		c := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: m10HookHost}}}
		resp, err := c.Get("https://127.0.0.1:" + s.port + "/")
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}
	s.cert.Store(one)
	if err := ask(itsCA); err != nil {
		t.Error(err)
	}
	if err := ask(othersCA); err == nil {
		t.Error("a client that trusts another authority takes the certificate")
	}
	s.cert.Store(other)
	if err := ask(othersCA); err != nil {
		t.Errorf("after the change of the certificate: %v", err)
	}
	port := s.port
	s.stop()
	if err := ask(othersCA); err == nil {
		t.Error("the website answers while it is stopped")
	}
	s.start(context.Background(), t)
	if err := ask(othersCA); err != nil || s.port != port {
		t.Errorf("started again at port %s, before %s: %v", s.port, port, err)
	}
}

func TestMonitorsUnitTold(t *testing.T) {
	d := func(id, kind, severity, host, title string) m10Delivery {
		return m10Delivery{ID: id, Kind: kind, Severity: severity, HostID: host, Title: title, Signed: true}
	}
	unsigned := d("5", "alert.resolved", "critical", "h1", "shop is up again")
	unsigned.Signed = false
	doubtful := d("7", "alert.firing", "critical", "h1", "web is down")
	doubtful.Body = "web has not passed a check since 14:05 UTC: the connection was refused. The connection of the host that checks it can also be the cause: no other monitor there can tell."
	got := monitorsMessages([]m10Delivery{
		d("1", "alert.firing", "critical", "h1", "Host offline on agent"),
		d("2", "alert.resolved", "critical", "h1", "Resolved: Host offline on agent"),
		d("3", "change.failed", "warning", "h1", "monitors.monitor.create failed"),
		d("4", "alert.firing", "critical", "h1", "shop is down"),
		d("4", "alert.firing", "critical", "h1", "shop is down"),
		unsigned,
		d("6", "alert.firing", "warning", "", "The certificate of vault ends in 10 days"),
		doubtful,
	}, map[string]string{"h1": "agent"})
	want := []string{"alert.firing critical agent: shop is down",
		"alert.resolved critical agent: shop is up again, without a valid signature",
		"alert.firing warning no host: The certificate of vault ends in 10 days",
		"alert.firing critical agent: web is down, in doubt"}
	if !slices.Equal(got, want) {
		t.Errorf("the messages are %q, want %q", got, want)
	}
	if err := monitorsTold(want[:1], "alert.firing critical agent: (shop|web) is down"); err != nil {
		t.Error(err)
	}
	for name, want := range map[string][]string{"one too many": nil, "one too few": {".*", ".*"}, "another": {"alert.firing critical agent: shop is"}} {
		if err := monitorsTold(got[:1], want...); err == nil {
			t.Errorf("%s: %q passes as %q", name, got[:1], want)
		}
	}
}

func TestMonitorsUnitAll(t *testing.T) {
	m := func(name, place, state, detail string) monitorsctl.Monitor {
		return monitorsctl.Monitor{Name: name, PlaceID: place, State: state, Detail: detail}
	}
	l := monitorsctl.MonitorList{Monitors: []monitorsctl.Monitor{m("a", "h1", "unmeasured", "agent is offline"), m("b", "h2", "up", ""),
		m("c", "h1", "paused", "")}}
	if err := monitorsAll("h1", "unmeasured", "it is late", "agent is offline")(l); err != nil {
		t.Error(err)
	}
	for name, accept := range map[string]func(monitorsctl.MonitorList) error{
		"another state": monitorsAll("", "up"), "another reason": monitorsAll("h1", "unmeasured", "it is late"), "no monitor": monitorsAll("h3", "up"),
	} {
		if err := accept(l); err == nil {
			t.Errorf("%s passes", name)
		}
	}
}

func TestMonitorsUnitGap(t *testing.T) {
	stopped := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	e := func(minutes int, state, detail string) monitorsctl.Event {
		return monitorsctl.Event{At: stopped.Add(time.Duration(minutes) * time.Minute), State: state, Detail: detail}
	}
	gap, before := e(3, "unmeasured", "the controller was not checking"), e(-9, "up", "")
	if err := monitorsGap([]monitorsctl.Event{e(6, "up", ""), gap, before, e(-10, "waiting", "")}, stopped); err != nil {
		t.Error(err)
	}
	for name, events := range map[string][]monitorsctl.Event{
		"no gap":         {before},
		"down after it":  {e(7, "up", ""), e(6, "down", "no answer within 10 s"), gap, before},
		"another reason": {e(6, "up", ""), e(3, "unmeasured", "agent is offline"), before},
	} {
		if err := monitorsGap(events, stopped); err == nil {
			t.Errorf("%s passes", name)
		}
	}
}

// TestMonitorsUnitPace judges two monitors over two minutes, whose checks begin 3 s after their turn unless the case
// says otherwise.
func TestMonitorsUnitPace(t *testing.T) {
	const from, to = int64(1_790_000_010), int64(1_790_000_130) // from is a multiple of 30
	line := func(id string, late ...int64) string {
		var at []string
		for i, l := range late {
			if l >= 0 {
				at = append(at, fmt.Sprint(from+int64(i)*30+int64(monitorsctl.Turn(id, 30))+l))
			}
		}
		slices.Reverse(at) // SQLite promises no order
		return id + "|1|" + strings.Join(at, ",") + "\n"
	}
	late, err := monitorsPace(line("a", 3, 20, 3, 3)+line("b", 3, 3, 3, 3), 2, 30, from, to)
	if err != nil || !slices.Equal(late, []int64{3, 3, 3, 3, 3, 3, 3, 20}) {
		t.Errorf("the checks are late by %d s, %v", late, err)
	}
	// One failed check, and the next one 20 s after it, which is long after the turn between them.
	turn := from + int64(monitorsctl.Turn("a", 30))
	failed := fmt.Sprintf("a|2|%d,%d,%d,%d\n", turn+3, turn+29, turn+51, turn+93)
	if late, err := monitorsPace(failed, 1, 30, from, to); err != nil || !slices.Equal(late, []int64{2, 3, 3}) {
		t.Errorf("the checks of an undecided monitor are late by %d s, %v", late, err)
	}
	var most strings.Builder
	for i := range 39 {
		most.WriteString(line(fmt.Sprintf("m%d", i), 3, 3, 3, 3))
	}
	if _, err := monitorsPace(most.String(), 40, 30, from, to); err == nil || !strings.Contains(err.Error(), "1 of 40 monitors") {
		t.Errorf("one monitor of 40 is missing: %v", err)
	}
	for _, c := range []struct{ name, out, want string }{
		{"one of several outcomes too late", strings.Replace(line("a", 3, 21, 3, 3), "|1|", "|2|", 1) + line("b", 3, 3, 3, 3), "21 s late"},
		{"the same times with one outcome", strings.Replace(failed, "|2|", "|1|", 1) + line("b", 3, 3, 3, 3), "21 s late"},
		{"one too late", line("a", 3, 21, 3, 3) + line("b", 3, 3, 3, 3), "21 s late"},
		{"one missing", line("a", 0, -1, -1, 0) + line("b", 3, 3, 3, 3), "a: none for 90 s"},
		{"a monitor missing", line("a", 3, 3, 3, 3), "1 of 2 monitors"},
		{"none at all", "", "2 of 2 monitors"},
		{"not a time", "a|1|x\n", "read when"},
	} {
		if _, err := monitorsPace(c.out, 2, 30, from, to); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// TestMonitorsUnitSQL runs the statements of step load on a migrated controller database.
func TestMonitorsUnitSQL(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", "file:"+fpUnitControllerDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1) // changes() is that of the connection
	for i, name := range []string{"many-a-0", "many-a-1", "own-0"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO monitors_monitors (n, id, name, kind, target, server_name, expect_status, expect_text,
			no_redirects, accept_untrusted, interval_s, timeout_s, down_after, up_after, cert_days, severity, created_at, updated_at)
			VALUES (?1, 'id-' || ?1, ?2, 'http', 'https://10.0.2.2:1/', '', '200-299', '', 0, 0, 60, 10, 3, 2, 0, 'critical', 0, 0)`, i, name); err != nil {
			t.Fatal(err)
		}
	}
	// The second one failed once, and the third one does not belong to the load.
	if _, err := db.ExecContext(ctx, `INSERT INTO monitors_results (at, monitor, code, ms) VALUES
		(99, 0, 0, 5), (100, 0, 0, 5), (130, 0, 0, 5), (161, 0, 0, 5), (100, 1, 0, 5), (130, 1, 6, 5), (100, 2, 0, 5)`); err != nil {
		t.Fatal(err)
	}
	update, count, _ := strings.Cut(monitorsHurry, ";")
	if _, err := db.ExecContext(ctx, update); err != nil {
		t.Fatal(err)
	}
	var changed, slow int
	if err := db.QueryRowContext(ctx, count).Scan(&changed); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM monitors_monitors WHERE interval_s = 60`).Scan(&slow); err != nil {
		t.Fatal(err)
	}
	if changed != 2 || slow != 1 {
		t.Errorf("%d monitors got the interval of the load and %d kept theirs, want 2 and 1", changed, slow)
	}
	rows, err := db.QueryContext(ctx, monitorsBegun(100, 160)+" ORDER BY m.n")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var id, outcomes, began string
		if err := rows.Scan(&id, &outcomes, &began); err != nil {
			t.Fatal(err)
		}
		got = append(got, id+"|"+outcomes+"|"+began)
	}
	if want := []string{"id-0|1|100,130", "id-1|2|100,130"}; rows.Err() != nil || !slices.Equal(got, want) {
		t.Errorf("the checks between 100 and 160 are %q, %v; want %q", got, rows.Err(), want)
	}
}

const (
	monitorsJob  = "vm-monitors"
	monitorsStep = "Run the monitors harness"
	// monitorsTimeout is the -timeout in minutes of the step.
	monitorsTimeout = 60
)

// monitorsWorkflow checks the text of harness.yml for TestMonitors, which runs nowhere else: the vm-monitors job has the
// vm jobs' setup, a limit of 20 minutes more than its step, and the step with the lab's flags, a work directory of its
// own and its logs when it fails.
func monitorsWorkflow(yml string) error {
	job, ok := m3dxExpoJob(yml, monitorsJob)
	if !ok {
		return fmt.Errorf("harness: the workflow has no %s job", monitorsJob)
	}
	for _, name := range fpYmlJobs(yml) {
		if other, _ := m3dxExpoJob(yml, name); name != monitorsJob && strings.Contains(other, "TestMonitors") {
			return fmt.Errorf("harness: the %s job holds TestMonitors, which belongs to the %s job", name, monitorsJob)
		}
	}
	for _, want := range slices.Concat([]string{
		"needs: build", "runs-on: ubuntu-24.04", fmt.Sprintf("timeout-minutes: %d\n", monitorsTimeout+20), "fail-fast: false",
		"os: [ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, debian-12, debian-13]", "if: failure()", "name: logs-monitors-${{ matrix.os }}",
		"harness-monitors/**/*.log",
	}, m4lSetup) {
		if !strings.Contains(job, want) {
			return fmt.Errorf("harness: the %s job lacks %s", monitorsJob, want)
		}
	}
	run, ok := m4lStep(job, monitorsStep)
	if !ok {
		return fmt.Errorf("harness: the %s job has no step named %q", monitorsJob, monitorsStep)
	}
	for _, want := range []string{
		fmt.Sprintf("-timeout %dm ", monitorsTimeout), "-run '^TestMonitors$'", "-os ${{ matrix.os }} -monitors\n",
		`-bin "$GITHUB_WORKSPACE/bin/darkpanel-linux-amd64"`, `-m2 "$GITHUB_WORKSPACE/bin/harness"`, `-commit "$GITHUB_SHA"`,
		`-workdir "$RUNNER_TEMP/harness-monitors"`, `-cache "$HOME/.cache/darkpanel-harness"`,
	} {
		if !strings.Contains(run, want) {
			return fmt.Errorf("harness: the step %q lacks %s", monitorsStep, want)
		}
	}
	return nil
}

// TestMonitorsUnitWorkflow checks the committed workflow and that the check refuses each break of the job.
func TestMonitorsUnitWorkflow(t *testing.T) {
	if monitorsDeadline+10*time.Minute > monitorsTimeout*time.Minute {
		t.Errorf("the test's deadline %s leaves less than 10 of the step's %d minutes for the cleanups that stop the VMs", monitorsDeadline, monitorsTimeout)
	}
	b, err := os.ReadFile("../../.github/workflows/harness.yml")
	if err != nil {
		t.Fatal(err)
	}
	yml := string(b)
	if err := monitorsWorkflow(yml); err != nil {
		t.Fatal(err)
	}
	job, _ := m3dxExpoJob(yml, monitorsJob)
	for _, c := range []struct{ from, to string }{
		{"  vm-monitors:\n", "  vm-other:\n"},
		{"needs: build", "needs: other"},
		{"timeout-minutes: 80", "timeout-minutes: 60"},
		{", debian-13]", "]"},
		{"actions/setup-go@", "actions/setup-node@"},
		{monitorsStep, "Run it"},
		{"-timeout 60m", "-timeout 50m"},
		{"'^TestMonitors$'", "'^TestM10$'"},
		{" -monitors\n", "\n"},
		{"/bin/harness\"\n", "/bin\"\n"},
		{"-workdir \"$RUNNER_TEMP/harness-monitors\"", "-workdir \"$RUNNER_TEMP/harness-m10\""},
		{"/harness-monitors/**/*.log", "/harness-m10/**/*.log"},
		{"name: logs-monitors-", "name: logs-m10-"},
	} {
		if n := strings.Count(job, c.from); n != 1 {
			t.Errorf("the %s job holds %q %d times, want once", monitorsJob, c.from, n)
			continue
		}
		if monitorsWorkflow(strings.Replace(yml, job, strings.Replace(job, c.from, c.to, 1), 1)) == nil {
			t.Errorf("a %s job with %q in place of %q passes", monitorsJob, c.to, c.from)
		}
	}
	if monitorsWorkflow(strings.Replace(yml, "'^TestM10$'", "'^TestM10$|^TestMonitors$'", 1)) == nil {
		t.Error("another job that runs TestMonitors passes")
	}
}
