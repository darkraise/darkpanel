package cli

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/spf13/cobra"
)

// journalQuery is the read whose entries printJournal writes.
const journalQuery = "services.journal.query"

// printJournal writes a page of journal entries as journalctl does: the oldest
// first, each with its time here, its unit and its message. The API has the newest
// first, since a page runs back from there.
func printJournal(cmd *cobra.Command, out json.RawMessage) error {
	var page struct {
		Entries []struct {
			Time      int64  `json:"time"`
			Unit      string `json:"unit"`
			PID       int    `json:"pid"`
			Message   string `json:"message"`
			Truncated bool   `json:"truncated"`
		} `json:"entries"`
		More   bool   `json:"more"`
		Cursor string `json:"cursor"`
	}
	if err := json.Unmarshal(out, &page); err != nil {
		return fmt.Errorf("decode the journal entries: %w", err)
	}
	w := cmd.OutOrStdout()
	if len(page.Entries) == 0 {
		if _, err := fmt.Fprintln(w, "(none)"); err != nil {
			return err
		}
	}
	for _, e := range slices.Backward(page.Entries) {
		from := e.Unit
		if e.PID != 0 {
			from += "[" + strconv.Itoa(e.PID) + "]"
		}
		if from != "" {
			from += ": "
		}
		message := e.Message
		if e.Truncated {
			message += " (cut)"
		}
		if _, err := fmt.Fprintf(w, "%s  %s%s\n", time.UnixMicro(e.Time).Local().Format("2006-01-02 15:04:05"),
			sanitize(from), sanitizeLines(message)); err != nil {
			return err
		}
	}
	if page.More {
		_, err := fmt.Fprintf(cmd.ErrOrStderr(), "There are older entries. Add --cursor '%s' to see them.\n", sanitize(page.Cursor))
		return err
	}
	return nil
}
