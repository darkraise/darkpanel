package cli

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestPrintJournal(t *testing.T) {
	at := func(us int64) string { return time.UnixMicro(us).Local().Format("2006-01-02 15:04:05") }
	for _, c := range []struct{ out, stdout, stderr string }{
		{`{"entries":[
			{"time":1798430042000000,"priority":6,"unit":"init.scope","pid":1,"message":"Finished it."},
			{"time":1798430041000000,"priority":6,"unit":"job.service","pid":42,"message":"one\ntwo\u001b[2J","truncated":true},
			{"time":1798430040628584,"priority":null,"message":"first"}],"more":true,"cursor":"s=1;i=2"}`,
			at(1798430040628584) + "  first\n" + at(1798430041000000) + "  job.service[42]: one\n    two\\x1b[2J (cut)\n" +
				at(1798430042000000) + "  init.scope[1]: Finished it.\n",
			"There are older entries. Add --cursor 's=1;i=2' to see them.\n"},
		{`{"entries":[],"more":false}`, "(none)\n", ""},
		{`{"entries":[],"more":true,"cursor":"s=1' x"}`, "(none)\n", "There are older entries.\n"},
	} {
		var out, errOut bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		if err := printJournal(cmd, json.RawMessage(c.out)); err != nil {
			t.Fatal(err)
		}
		if out.String() != c.stdout || errOut.String() != c.stderr {
			t.Errorf("%s\nprints %q and %q, want %q and %q", c.out, out.String(), errOut.String(), c.stdout, c.stderr)
		}
	}
}
