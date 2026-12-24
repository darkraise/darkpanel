package platform

import (
	"strings"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// aptCauses maps apt's and dpkg's messages to codes, first match wins: a
// held lock is checked first because a busy apt prints nothing else.
var aptCauses = []struct {
	code    errcode.Code
	phrases []string
}{
	{errcode.SystemAptBusy, []string{"Could not get lock", "Unable to acquire the dpkg frontend lock", "Unable to lock the administration directory"}},
	{errcode.SystemDpkgInterrupted, []string{"dpkg was interrupted"}},
	{errcode.SystemDiskFull, []string{"You don't have enough free space", "No space left on device"}},
	{errcode.SystemRepoSignature, []string{
		"is not signed", "GPG error", "signatures couldn't be verified", "signatures were invalid", "NO_PUBKEY", "EXPKEYSIG",
	}},
	{errcode.SystemBrokenPackages, []string{"held broken packages", "unmet dependencies", "Unmet dependencies", "Unable to correct problems"}},
}

var urlUser = lazyregexp.New(`://[^/\s"'@]+@`)

// AptWords is what apt or dpkg printed, for a person to read: without the user
// and password that the URL of a package source can hold.
func AptWords(s string) string { return urlUser.ReplaceAllString(s, "://[redacted]@") }

// ClassifyApt returns the code of a failed apt or dpkg run from its output,
// system.apt_failed when no known cause appears.
func ClassifyApt(out []byte) errcode.Code {
	s := string(out)
	for _, c := range aptCauses {
		for _, p := range c.phrases {
			if strings.Contains(s, p) {
				return c.code
			}
		}
	}
	return errcode.SystemAptFailed
}
