package records

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// guardCases are the rows of the guard table: what changes in a zone, and every finding, as its keys and its message.
var guardCases = map[string]struct {
	zone, change string
	want         []string
}{
	"mail: the last MX goes": {"@ MX 10 mx.example.net.", "- @ MX 10 mx.example.net.",
		[]string{"cloudflare.mail/last/example.com: After this example.com has no MX record, so mail to it can be refused."}},
	"mail: it moves to another name": {"@ MX 10 mx.example.net.", "@ MX 10 mx.example.net. > sub MX 10 mx.example.net.",
		[]string{"cloudflare.mail/last/example.com: After this example.com has no MX record, so mail to it can be refused."}},
	"mail: the last MX goes, a wildcard has one": {"* MX 10 mx.example.net.\nsub MX 10 mx2.example.net.", "- sub MX 10 mx2.example.net.", nil},
	"mail: it goes, and the name keeps an address": {"* MX 10 mx.example.net.\nsub MX 10 mx2.example.net.\nsub A 203.0.113.10", "- sub MX 10 mx2.example.net.",
		[]string{"cloudflare.mail/last/sub.example.com: After this sub.example.com has no MX record, so mail to it can be refused."}},
	"mail: one of two MX goes": {"@ MX 10 mx1.example.net.\n@ MX 20 mx2.example.net.", "- @ MX 10 mx1.example.net.", nil},
	"mail: the server loses its address": {"@ MX 10 mail\nmail A 203.0.113.20", "- mail A 203.0.113.20",
		[]string{"cloudflare.mail/target-gone/example.com/mail.example.com: mail.example.com receives the mail of example.com and would have no address."}},
	"mail: the server gets another address": {"@ MX 10 mail\nmail A 203.0.113.20", "mail A 203.0.113.20 > mail A 203.0.113.21",
		[]string{"cloudflare.mail/target-moved/example.com/mail.example.com: mail.example.com receives the mail of example.com and would answer another address."}},
	"mail: the server gets one more address": {"@ MX 10 mail\nmail A 203.0.113.20", "+ mail AAAA 2001:db8::20",
		[]string{"cloudflare.mail/target-moved/example.com/mail.example.com: mail.example.com receives the mail of example.com and would answer another address."}},
	"mail: the server gets behind the proxy": {"@ MX 10 mail\nmail A 203.0.113.20", "mail A 203.0.113.20 > mail A 203.0.113.20 proxied",
		[]string{"cloudflare.mail/target-proxied/example.com/mail.example.com: mail.example.com receives the mail of example.com and would be behind Cloudflare's proxy, which passes no mail."}},
	"mail: the server gets other name servers": {"@ MX 10 mx.sub\nmx.sub A 203.0.113.20", "+ sub NS ns1.example.org.",
		[]string{"cloudflare.mail/target-moved/example.com/mx.sub.example.com: mx.sub.example.com receives the mail of example.com and would be left to the name server ns1.example.org.",
			"cloudflare.names/delegation/mx.sub.example.com: 1 name at or below sub.example.com stops answering from here: mx.sub.example.com."}},
	"mail: it gets others than now": {"@ MX 10 mx.sub\nsub NS ns1.example.org.", "sub NS ns1.example.org. > sub NS ns2.example.org.",
		[]string{"cloudflare.mail/target-moved/example.com/mx.sub.example.com: mx.sub.example.com receives the mail of example.com and would be left to the name server ns2.example.org."}},
	"mail: it gets one more": {"@ MX 10 mx.sub\nsub NS ns1.example.org.", "+ sub NS ns2.example.org.",
		[]string{"cloudflare.mail/target-moved/example.com/mx.sub.example.com: mx.sub.example.com receives the mail of example.com and would be left to the name servers ns1.example.org and ns2.example.org."}},
	"mail: they go, and a wildcard answers": {"@ MX 10 mx.sub\nsub NS ns1.example.org.\n* A 203.0.113.99", "- sub NS ns1.example.org.",
		[]string{"cloudflare.mail/target-moved/example.com/mx.sub.example.com: mx.sub.example.com receives the mail of example.com and would no longer be answered by ns1.example.org."}},
	"mail: they go, and nothing answers": {"@ MX 10 mx.sub\nsub NS ns1.example.org.", "- sub NS ns1.example.org.",
		[]string{"cloudflare.mail/target-gone/example.com/mx.sub.example.com: mx.sub.example.com receives the mail of example.com and would have no address."}},
	"mail: the address of its name server goes": {"@ MX 10 mx.sub\nsub NS ns1.sub\nns1.sub A 203.0.113.5", "- ns1.sub A 203.0.113.5",
		[]string{"cloudflare.mail/target-gone/example.com/mx.sub.example.com: mx.sub.example.com receives the mail of example.com and would have no address."}},
	"mail: the domain takes no mail":   {"@ MX 0 .\n@ A 203.0.113.10", "- @ MX 0 .", nil},
	"mail: the domain is to take none": {"@ MX 10 mx.example.net.", "@ MX 10 mx.example.net. > @ MX 0 .", nil},
	"mail: a server of five domains and a service": {"a MX 10 mail\nb MX 10 mail\nb MX 20 mail\nc MX 10 mail\nd MX 10 mail\ne MX 10 mail\n_submission._tcp SRV 5 6 7 mail\nmail A 203.0.113.20",
		"- mail A 203.0.113.20",
		[]string{"cloudflare.mail/target-gone/a.example.com/mail.example.com, cloudflare.mail/target-gone/b.example.com/mail.example.com, cloudflare.mail/target-gone/c.example.com/mail.example.com, " +
			"cloudflare.mail/target-gone/d.example.com/mail.example.com, cloudflare.mail/target-gone/e.example.com/mail.example.com: mail.example.com receives the mail of a.example.com, b.example.com, c.example.com and 2 more and would have no address.",
			"cloudflare.mail/target-gone/_submission._tcp.example.com/mail.example.com: mail.example.com serves _submission._tcp.example.com and would have no address."}},
	"mail: a service gets behind the proxy": {"_sip._tcp SRV 5 6 7 sip\nsip CNAME pbx\npbx A 203.0.113.20", "pbx A 203.0.113.20 > pbx A 203.0.113.20 proxied",
		[]string{"cloudflare.mail/target-proxied/_sip._tcp.example.com/sip.example.com: sip.example.com serves _sip._tcp.example.com and would be behind Cloudflare's proxy, which passes HTTP and HTTPS only."}},
	"mail: the first address of the server": {"@ MX 10 mail", "+ mail A 203.0.113.20", nil},
	"mail: a server elsewhere":              {"@ MX 10 mx.example.net.\nmail A 203.0.113.20", "- mail A 203.0.113.20", nil},
	"mail: the SPF record is changed": {`@ TXT "v=spf1 -all"`, `@ TXT "v=spf1 -all" > @ TXT "v=spf1 mx -all"`,
		[]string{"cloudflare.mail/sender/example.com: This record tells receivers who may send mail for example.com."}},
	"mail: the SPF record goes": {`@ TXT "V=SPF1"`, `- @ TXT "V=SPF1"`,
		[]string{"cloudflare.mail/sender/example.com: This record tells receivers who may send mail for example.com."}},
	"mail: the DMARC record goes": {`_dmarc.sub TXT "v=DMARC1; p=none"`, `- _dmarc.sub TXT "v=DMARC1; p=none"`,
		[]string{"cloudflare.mail/sender/_dmarc.sub.example.com: This record tells receivers who may send mail for sub.example.com."}},
	"mail: a DKIM record is proxied": {"k1._domainkey CNAME dkim.example.net.", "k1._domainkey CNAME dkim.example.net. > k1._domainkey CNAME dkim.example.net. proxied",
		[]string{"cloudflare.mail/sender/k1._domainkey.example.com: This record tells receivers who may send mail for example.com."}},
	"mail: the DKIM names go to others": {"_domainkey NS ns1.example.net.", "- _domainkey NS ns1.example.net.",
		[]string{"cloudflare.mail/sender/_domainkey.example.com: This record tells receivers who may send mail for example.com."}},
	"mail: a second one, both without quotes": {"@ TXT v=spf1 -all", "+ @ TXT v=spf1 mx -all",
		[]string{"cloudflare.mail/spf/example.com: example.com would have 2 SPF records, and receivers then treat SPF as failed. Put them into one."}},
	"mail: a text that is no SPF record": {`@ TXT "v=spf10 -all"`, `- @ TXT "v=spf10 -all"`, nil},
	"mail: the first SPF record":         {`@ TXT "text"`, `+ @ TXT "v=spf1 -all"`, nil},
	"mail: a second SPF record": {`@ TXT "v=spf1 -all"`, `+ @ TXT "v=spf1 " "mx -all"`,
		[]string{"cloudflare.mail/spf/example.com: example.com would have 2 SPF records, and receivers then treat SPF as failed. Put them into one."}},
	"mail: another text becomes one": {"@ TXT \"v=spf1 -all\"\n@ TXT \"text\"", `@ TXT "text" > @ TXT "v=spf1 mx -all"`,
		[]string{"cloudflare.mail/spf/example.com: example.com would have 2 SPF records, and receivers then treat SPF as failed. Put them into one."}},
	"mail: one of two goes": {"@ TXT \"v=spf1 -all\"\n@ TXT \"v=spf1 mx -all\"", `- @ TXT "v=spf1 -all"`,
		[]string{"cloudflare.mail/sender/example.com: This record tells receivers who may send mail for example.com."}},
	"mail: an unlocked MX of Email Routing": {"@ MX 10 route1.mx.cloudflare.net.", "@ MX 10 route1.mx.cloudflare.net. > @ MX 10 mx.example.net.",
		[]string{"cloudflare.mail/routing/example.com: This record belongs to Email Routing, which is unlocked. Cloudflare deletes it when Email Routing is switched off."}},
	"mail: its priority": {"@ MX 10 route1.mx.cloudflare.net.", "@ MX 10 route1.mx.cloudflare.net. > @ MX 20 route1.mx.cloudflare.net.",
		[]string{"cloudflare.mail/routing/example.com: This record belongs to Email Routing, which is unlocked. Cloudflare deletes it when Email Routing is switched off."}},

	"names: www goes": {"www A 203.0.113.10", "- www A 203.0.113.10",
		[]string{"cloudflare.names/visitors/www.example.com: Visitors of www.example.com get no answer after this."}},
	"names: the domain itself moves": {"@ A 203.0.113.10", "@ A 203.0.113.10 > web A 203.0.113.10",
		[]string{"cloudflare.names/visitors/example.com: Visitors of example.com get no answer after this."}},
	"names: www gets another address": {"www A 203.0.113.10", "www A 203.0.113.10 > www A 203.0.113.11", nil},
	"names: the target of www goes": {"www CNAME web\nweb A 203.0.113.10", "- web A 203.0.113.10",
		[]string{"cloudflare.names/visitors/www.example.com: Visitors of www.example.com get no answer after this.",
			"cloudflare.names/pointer/www.example.com: www.example.com points to this name and would stop answering."}},
	"names: a wildcard goes": {"* A 203.0.113.10", "- * A 203.0.113.10",
		[]string{"cloudflare.names/visitors/www.example.com: Visitors of www.example.com get no answer after this.",
			"cloudflare.names/wildcard/*.example.com: Every name below example.com without a record of its own is affected."}},
	"names: a wildcard is changed": {`*.sub MX 10 mx.example.net.`, "*.sub MX 10 mx.example.net. > *.sub MX 20 mx.example.net.",
		[]string{"cloudflare.names/wildcard/*.sub.example.com: Every name below sub.example.com without a record of its own is affected."}},
	"names: a wildcard comes": {"", "+ * A 203.0.113.10", nil},
	"names: a delegation over three names": {"a.sub A 203.0.113.10\na.sub AAAA 2001:db8::1\nb.sub TXT \"text\"\nx.y.sub A 203.0.113.10\nother A 203.0.113.10", "+ sub NS ns1.example.org.",
		[]string{"cloudflare.names/delegation/a.sub.example.com, cloudflare.names/delegation/b.sub.example.com, cloudflare.names/delegation/x.y.sub.example.com: " +
			"3 names at or below sub.example.com stop answering from here: a.sub.example.com, b.sub.example.com and x.y.sub.example.com."}},
	"names: a delegation above another": {"a.sub NS ns1.example.org.\nb.a.sub A 203.0.113.10", "+ sub NS ns2.example.org.",
		[]string{"cloudflare.names/delegation/a.sub.example.com: 1 name at or below sub.example.com stops answering from here: a.sub.example.com."}},
	"names: it goes, and the one below counts again": {"a.sub NS ns1.example.org.\nb.a.sub A 203.0.113.10\nsub NS ns2.example.org.", "- sub NS ns2.example.org.",
		[]string{"cloudflare.names/delegation/a.sub.example.com: 1 name at or below sub.example.com answers from here again: a.sub.example.com."}},
	"names: its second name server": {"a.sub A 203.0.113.10\nsub NS ns1.example.org.", "+ sub NS ns2.example.org.", nil},
	"names: one of its two goes":    {"a.sub A 203.0.113.10\nsub NS ns1.example.org.\nsub NS ns2.example.org.", "- sub NS ns1.example.org.", nil},
	"names: it goes": {"b.sub A 203.0.113.10\na.sub A 203.0.113.10\nsub NS ns1.example.org.", "- sub NS ns1.example.org.",
		[]string{"cloudflare.names/delegation/a.sub.example.com, cloudflare.names/delegation/b.sub.example.com: " +
			"2 names at or below sub.example.com answer from here again: a.sub.example.com and b.sub.example.com."}},
	"names: it moves to another name": {"a.sub A 203.0.113.10\na.new A 203.0.113.10\nsub NS ns1.example.org.", "sub NS ns1.example.org. > new NS ns1.example.org.",
		[]string{"cloudflare.names/delegation/a.new.example.com: 1 name at or below new.example.com stops answering from here: a.new.example.com.",
			"cloudflare.names/delegation/a.sub.example.com: 1 name at or below sub.example.com answers from here again: a.sub.example.com."}},
	"names: a delegation whose name server is below another": {"dc1.corp NS ns1.example.net.\nns1.dc1.corp A 203.0.113.10", "+ corp NS ns1.dc1.corp",
		[]string{"cloudflare.names/delegation/dc1.corp.example.com: 1 name at or below corp.example.com stops answering from here: dc1.corp.example.com.",
			"cloudflare.names/delegation/ns1.dc1.corp.example.com: 1 name at or below dc1.corp.example.com answers from here again: ns1.dc1.corp.example.com."}},
	"names: it goes, and the other one counts again": {"dc1.corp NS ns1.example.net.\nns1.dc1.corp A 203.0.113.10\ncorp NS ns1.dc1.corp", "- corp NS ns1.dc1.corp",
		[]string{"cloudflare.names/delegation/ns1.dc1.corp.example.com: 1 name at or below dc1.corp.example.com stops answering from here: ns1.dc1.corp.example.com.",
			"cloudflare.names/delegation/dc1.corp.example.com: 1 name at or below corp.example.com answers from here again: dc1.corp.example.com."}},
	"names: it moves away from there": {"dc1.corp NS ns1.example.net.\nns1.dc1.corp A 203.0.113.10\ncorp NS ns1.dc1.corp\na.new A 203.0.113.10", "corp NS ns1.dc1.corp > new NS ns1.dc1.corp",
		[]string{"cloudflare.names/delegation/ns1.dc1.corp.example.com: 1 name at or below dc1.corp.example.com stops answering from here: ns1.dc1.corp.example.com.",
			"cloudflare.names/delegation/a.new.example.com: 1 name at or below new.example.com stops answering from here: a.new.example.com.",
			"cloudflare.names/delegation/dc1.corp.example.com: 1 name at or below corp.example.com answers from here again: dc1.corp.example.com."}},
	"names: it goes, and a CNAME below it leads nowhere": {"a.sub CNAME gone\nsub NS ns1.example.org.", "- sub NS ns1.example.org.",
		[]string{"cloudflare.names/delegation/a.sub.example.com: 1 name at or below sub.example.com answers from here again: a.sub.example.com."}},
	"names: one that nobody can ask comes over a CNAME": {"a.sub CNAME web\nweb A 203.0.113.10", "+ sub NS ns1.sub",
		[]string{"cloudflare.names/delegation/a.sub.example.com: 1 name at or below sub.example.com stops answering from here: a.sub.example.com."}},
	"names: www gets a name server that nobody can ask": {"* A 203.0.113.10", "+ www NS ns1.www",
		[]string{"cloudflare.names/visitors/www.example.com: Visitors of www.example.com get no answer after this.",
			"cloudflare.names/leaves/www.example.com: www.example.com is answered by *.example.com today. With this record it has no address."}},
	"names: a delegation moves to a name below, where nobody can ask": {"b NS ns1.example.org.", "b NS ns1.example.org. > a.b NS ns1.a.b", nil},
	"names: a delegation over its own name server":                    {"ns1.sub A 203.0.113.10", "+ sub NS ns1.sub", nil},
	"names: it goes, and its name server stays":                       {"ns1.sub A 203.0.113.10\nsub NS ns1.sub", "- sub NS ns1.sub", nil},
	"names: its name server is one below it":                          {"ns1.sub A 203.0.113.10\nsub NS ns1.example.org.", "sub NS ns1.example.org. > sub NS ns1.sub", nil},
	"names: its name server is another":                               {"ns1.sub A 203.0.113.10\nsub NS ns1.sub", "sub NS ns1.sub > sub NS ns1.example.org.", nil},
	"names: CNAMEs that end here": {"d CNAME web\nb CNAME a\na CNAME web\nc CNAME web\nother CNAME web2\nweb A 203.0.113.10\nweb2 A 203.0.113.10", "- web A 203.0.113.10",
		[]string{"cloudflare.names/pointer/a.example.com, cloudflare.names/pointer/b.example.com, cloudflare.names/pointer/c.example.com, cloudflare.names/pointer/d.example.com: " +
			"a.example.com, b.example.com, c.example.com and 1 more point to this name and would stop answering."}},
	"names: a CNAME itself goes":                      {"shop CNAME web\nweb A 203.0.113.10", "- shop CNAME web", nil},
	"names: a CNAME gets a target without an address": {"shop CNAME web\nweb A 203.0.113.10", "shop CNAME web > shop CNAME nowhere", nil},
	"names: a name leaves a wildcard": {"* A 203.0.113.10", `+ api TXT "text"`,
		[]string{"cloudflare.names/leaves/api.example.com: api.example.com is answered by *.example.com today. With this record it has no address."}},
	"names: a name leaves it for an address":  {"* A 203.0.113.10", "+ api A 203.0.113.11", nil},
	"names: a name leaves it for a server":    {"* A 203.0.113.10", "+ api NS ns1.example.org.", nil},
	"names: a wildcard of texts loses a name": {`* TXT "text"`, "+ api MX 10 mx.example.net.", nil},

	"certificates: the first CAA record": {"", `+ @ CAA 0 issue "digicert.com"`,
		[]string{"cloudflare.certificates/issue/example.com: No CAA record for example.com would allow letsencrypt.org. Certificates that Nginx Proxy Manager and DERP servers renew can then fail. " +
			"Cloudflare adds it by itself only while its Universal SSL is on."}},
	"certificates: one for this authority":      {"", `+ @ CAA 0 issue "letsencrypt.org"`, nil},
	"certificates: one with a harmless setting": {"", `+ @ CAA 0 ISSUE "LetsEncrypt.org ; validationmethods=dns-01,http-01"`, nil},
	"certificates: one that is for reports":     {"", `+ @ CAA 0 iodef "mailto:a@example.com"`, nil},
	"certificates: one for dns-01 alone": {"", `+ sub CAA 0 issue "letsencrypt.org; validationmethods=dns-01"`,
		[]string{"cloudflare.certificates/issue/sub.example.com: No CAA record for sub.example.com would allow letsencrypt.org. Certificates that Nginx Proxy Manager and DERP servers renew can then fail. " +
			"Cloudflare adds it by itself only while its Universal SSL is on."}},
	"certificates: one for a single account": {"", `+ sub CAA 0 issue "letsencrypt.org; accounturi=https://acme-v02.api.letsencrypt.org/acme/acct/1"`,
		[]string{"cloudflare.certificates/issue/sub.example.com: No CAA record for sub.example.com would allow letsencrypt.org. Certificates that Nginx Proxy Manager and DERP servers renew can then fail. " +
			"Cloudflare adds it by itself only while its Universal SSL is on."}},
	"certificates: the record that allows it goes": {"@ CAA 0 issue \"letsencrypt.org\"\n@ CAA 0 issue \"digicert.com\"", `- @ CAA 0 issue "letsencrypt.org"`,
		[]string{"cloudflare.certificates/issue/example.com: No CAA record for example.com would allow letsencrypt.org. Certificates that Nginx Proxy Manager and DERP servers renew can then fail. " +
			"Cloudflare adds it by itself only while its Universal SSL is on."}},
	"certificates: the record that allows it is changed": {`@ CAA 0 issue "letsencrypt.org"`, `@ CAA 0 issue "letsencrypt.org" > @ CAA 0 issue "digicert.com"`,
		[]string{"cloudflare.certificates/issue/example.com: No CAA record for example.com would allow letsencrypt.org. Certificates that Nginx Proxy Manager and DERP servers renew can then fail. " +
			"Cloudflare adds it by itself only while its Universal SSL is on."}},
	"certificates: the last record goes":         {`@ CAA 0 issue "letsencrypt.org"`, `- @ CAA 0 issue "letsencrypt.org"`, nil},
	"certificates: it was not allowed before":    {`@ CAA 0 issue "digicert.com"`, `+ @ CAA 0 issue "sectigo.com"`, nil},
	"certificates: records of the name above it": {`@ CAA 0 issue "digicert.com"`, `+ sub CAA 0 issue "digicert.com"`, nil},
	"certificates: those above it allow, its not": {`@ CAA 0 issue "letsencrypt.org"`, `+ a.sub CAA 0 issue ";"`,
		[]string{"cloudflare.certificates/issue/a.sub.example.com: No CAA record for a.sub.example.com would allow letsencrypt.org. Certificates that Nginx Proxy Manager and DERP servers renew can then fail. " +
			"Cloudflare adds it by itself only while its Universal SSL is on."}},
	"certificates: a record moves away": {"@ CAA 0 issue \"digicert.com\"\nsub CAA 0 issue \"letsencrypt.org\"", `sub CAA 0 issue "letsencrypt.org" > new CAA 0 issue "letsencrypt.org"`,
		[]string{"cloudflare.certificates/issue/sub.example.com: No CAA record for sub.example.com would allow letsencrypt.org. Certificates that Nginx Proxy Manager and DERP servers renew can then fail. " +
			"Cloudflare adds it by itself only while its Universal SSL is on."}},
	"certificates: wildcards for another authority": {`@ CAA 0 issue "letsencrypt.org"`, `+ @ CAA 0 issuewild "digicert.com"`,
		[]string{"cloudflare.certificates/issuewild/example.com: Wildcard certificates of example.com from letsencrypt.org can then no longer be renewed."}},
	"certificates: wildcards by dns-01, as they are": {`@ CAA 0 issue "letsencrypt.org"`, `+ @ CAA 0 issuewild "letsencrypt.org; validationmethods=dns-01"`, nil},
	"certificates: wildcards by http-01, which cannot be": {`@ CAA 0 issue "letsencrypt.org"`, `+ @ CAA 0 issuewild "letsencrypt.org; validationmethods=http-01"`,
		[]string{"cloudflare.certificates/issuewild/example.com: Wildcard certificates of example.com from letsencrypt.org can then no longer be renewed."}},
	"certificates: their record goes, others count": {"@ CAA 0 issue \"digicert.com\"\n@ CAA 0 issuewild \"letsencrypt.org\"", `- @ CAA 0 issuewild "letsencrypt.org"`,
		[]string{"cloudflare.certificates/issuewild/example.com: Wildcard certificates of example.com from letsencrypt.org can then no longer be renewed."}},

	"origin: the proxy goes": {"shop A 203.0.113.10 proxied\napi A 203.0.113.10 proxied\nother A 203.0.113.11 proxied", "shop A 203.0.113.10 > shop A 203.0.113.10",
		[]string{"cloudflare.origin/203.0.113.10/api.example.com, cloudflare.origin/203.0.113.10/shop.example.com: 203.0.113.10 becomes public. An undo cannot hide it again."}},
	"origin: a new name shows it": {"shop A 203.0.113.10 proxied", "+ ssh A 203.0.113.10",
		[]string{"cloudflare.origin/203.0.113.10/shop.example.com: 203.0.113.10 becomes public. An undo cannot hide it again."}},
	"origin: another name shows it already": {"shop A 203.0.113.10 proxied\nssh A 203.0.113.10", "shop A 203.0.113.10 > shop A 203.0.113.10", nil},
	"origin: a proxied one beside it stays": {"shop A 203.0.113.10 proxied\nshop A 203.0.113.11 proxied", "shop A 203.0.113.10 > shop A 203.0.113.10", nil},
	"origin: the last proxied one goes": {"shop A 203.0.113.10 proxied\nshop A 203.0.113.11\nshop AAAA 2001:db8::1", "- shop A 203.0.113.10",
		[]string{"cloudflare.origin/2001:db8::1/shop.example.com, cloudflare.origin/203.0.113.11/shop.example.com: 2001:db8::1 and 203.0.113.11 become public. An undo cannot hide them again."}},
	"origin: a target outside": {"shop CNAME origin.example.net. proxied", "shop CNAME origin.example.net. > shop CNAME origin.example.net.",
		[]string{"cloudflare.origin/origin.example.net/shop.example.com: origin.example.net becomes public. An undo cannot hide it again."}},
	"origin: a CNAME to a name that shows it": {"shop CNAME web proxied\nweb A 203.0.113.10", "shop CNAME web > shop CNAME web", nil},
	"origin: an address nobody had":           {"shop A 203.0.113.10 proxied", "shop A 203.0.113.10 > shop A 203.0.113.11", nil},
	"origin: a mail server shows it": {"shop A 203.0.113.10 proxied", "+ @ MX 10 shop",
		[]string{"cloudflare.origin/203.0.113.10/shop.example.com: 203.0.113.10 becomes public. An undo cannot hide it again."}},
	"origin: a mail server showed it already": {"@ MX 10 shop\nshop A 203.0.113.10 proxied", "shop A 203.0.113.10 > shop A 203.0.113.10", nil},
	"origin: a name server shows it": {"shop A 203.0.113.10 proxied\nsub NS ns1.sub", "+ ns1.sub A 203.0.113.10",
		[]string{"cloudflare.origin/203.0.113.10/shop.example.com: 203.0.113.10 becomes public. An undo cannot hide it again."}},
	"origin: a name that other name servers had": {"shop A 203.0.113.10 proxied\nsub NS ns1.example.org.\na.sub A 203.0.113.10", "- sub NS ns1.example.org.",
		[]string{"cloudflare.names/delegation/a.sub.example.com: 1 name at or below sub.example.com answers from here again: a.sub.example.com.",
			"cloudflare.origin/203.0.113.10/shop.example.com: 203.0.113.10 becomes public. An undo cannot hide it again."}},
}

// TestExamineLeftovers: what stands below a delegation answers nobody, so a change of it hits nothing.
func TestExamineLeftovers(t *testing.T) {
	z := zone(t, `
		sub    NS ns1.example.org.
		a.sub  MX 10 mail
		a.sub  MX 10 route1.mx.cloudflare.net.
		b.sub  MX 10 mail
		a.sub  TXT "v=spf1 -all"
		*.sub  A 203.0.113.10
		a.sub  CAA 0 issue "letsencrypt.org"
		a.sub  CAA 0 issue "digicert.com"
		_dmarc.sub TXT "v=DMARC1; p=none"
		mail   A 203.0.113.20
	`)
	for _, s := range []string{
		"- b.sub MX 10 mail", "a.sub MX 10 route1.mx.cloudflare.net. > a.sub MX 10 mx.example.net.", `- a.sub TXT "v=spf1 -all"`, `+ a.sub TXT "v=spf1 mx -all"`,
		"- *.sub A 203.0.113.10", `- a.sub CAA 0 issue "letsencrypt.org"`, `- _dmarc.sub TXT "v=DMARC1; p=none"`, "- mail A 203.0.113.20",
	} {
		if got := findings(t, s, z, change(t, z, s)); got != nil {
			t.Errorf("%s: findings %s", s, strings.Join(got, "\n"))
		}
	}
}

func TestExamineGuards(t *testing.T) {
	for name, tc := range guardCases {
		z := zone(t, tc.zone)
		if got := findings(t, name, z, change(t, z, tc.change)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: findings\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
		}
		if strings.HasPrefix(name, "origin") {
			// In a paused zone nothing is behind the proxy.
			z.Paused = true
			got := findings(t, name, z, change(t, z, tc.change))
			if slices.ContainsFunc(got, func(f string) bool { return strings.HasPrefix(f, GuardOrigin) }) {
				t.Errorf("%s: in a paused zone %s", name, strings.Join(got, "\n"))
			}
		}
	}
}

// TestExamineTTLAndComment: they hit nothing, whatever the record is for.
func TestExamineTTLAndComment(t *testing.T) {
	edits := 0
	for name, tc := range guardCases {
		z := zone(t, tc.zone)
		z.InUse.Names = []core.UsedName{panelName, agentName, at("www", derpName), idle(at("mail", derpName))}
		for i := range z.Records {
			to := z.Records[i]
			to.TTL, to.Comment = 60, "mine"
			edits++
			if got := findings(t, name, z, Change{Name: to.Name, Before: &z.Records[i], After: &to}); got != nil {
				t.Errorf("%s: TTL and comment of %s: %s", name, to.ID, strings.Join(got, "\n"))
			}
		}
	}
	if edits < 100 {
		t.Errorf("%d edits tried", edits)
	}
}

// TestGuards: a plan names each guard that fails once, with all its messages.
func TestGuards(t *testing.T) {
	z := zone(t, "@ MX 10 mail\n_sip._tcp SRV 5 6 7 mail\nmail A 203.0.113.20 proxied\nwww CNAME mail\n@ A 203.0.113.20 proxied")
	got, err := Examine(z, change(t, z, "- mail A 203.0.113.20"))
	if err != nil {
		t.Fatal(err)
	}
	want := []core.Guard{
		{ID: "cloudflare.mail", Message: "mail.example.com receives the mail of example.com and would have no address. mail.example.com serves _sip._tcp.example.com and would have no address."},
		{ID: "cloudflare.names", Message: "Visitors of www.example.com get no answer after this. www.example.com points to this name and would stop answering."},
	}
	if guards := got.Guards(); !reflect.DeepEqual(guards, want) {
		t.Errorf("guards %+v\nwant %+v", guards, want)
	}
	if guards := (Report{}).Guards(); len(guards) != 0 {
		t.Errorf("a report without a finding has the guards %+v", guards)
	}
}

// TestHits: a refusal does not hide what the change would hit besides.
func TestHits(t *testing.T) {
	z := zone(t, "* A 203.0.113.10")
	z.InUse.Names = []core.UsedName{panelName}
	c := change(t, z, "- * A 203.0.113.10")
	refusal(t, "the wildcard goes", z, c, errcode.CloudflareRecordLocked, "", panelLoss+copyAdvice+"; "+panelPage)
	want := []string{"cloudflare.names/visitors/www.example.com", "cloudflare.names/wildcard/*.example.com", "cloudflare.names/used/panel.example.com/panel"}
	if got := Hits(z, c); !slices.Equal(got, want) {
		t.Errorf("it hits %q, want %q", got, want)
	}
}

// TestReverse: right after a change its own reverse hits only what the change itself left. A record that came to rest
// on it later adds a key.
func TestReverse(t *testing.T) {
	keys := func(z Zone, c Change) []string {
		t.Helper()
		got, err := Examine(z, c)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range got.Findings {
			out = append(out, f.Keys...)
		}
		return out
	}
	for name, tc := range map[string]struct {
		zone, change string
		left         []string // what the reverse hits right after the change
		later        string   // a record that comes afterwards
		more         []string // what it adds
	}{
		"a first mail server":     {"", "+ @ MX 10 mx.example.net.", []string{"cloudflare.mail/last/example.com"}, "www A 203.0.113.10", nil},
		"an SPF record":           {`@ TXT "v=spf1 -all"`, `@ TXT "v=spf1 -all" > @ TXT "v=spf1 mx -all"`, []string{"cloudflare.mail/sender/example.com"}, "www A 203.0.113.10", nil},
		"a deletion":              {"www A 203.0.113.10", "- www A 203.0.113.10", nil, "* A 203.0.113.11", nil},
		"an address for mail":     {"", "+ mail A 203.0.113.20", nil, "@ MX 10 mail", []string{"cloudflare.mail/target-gone/example.com/mail.example.com"}},
		"one more server of mail": {"@ MX 10 mail", "+ mail A 203.0.113.20", []string{"cloudflare.mail/target-gone/example.com/mail.example.com"}, "sub MX 10 mail", []string{"cloudflare.mail/target-gone/sub.example.com/mail.example.com"}},
		"a target of a CNAME":     {"", "+ web A 203.0.113.10", nil, "shop CNAME web", []string{"cloudflare.names/pointer/shop.example.com"}},
		"another server of the same mail": {"@ MX 10 mail\nwww A 203.0.113.10", "+ * A 203.0.113.20", []string{"cloudflare.mail/target-gone/example.com/mail.example.com", "cloudflare.names/wildcard/*.example.com"},
			"@ MX 20 mail2", []string{"cloudflare.mail/target-gone/example.com/mail2.example.com"}},
		"the proxy": {"shop A 203.0.113.10", "shop A 203.0.113.10 > shop A 203.0.113.10 proxied", []string{"cloudflare.origin/203.0.113.10/shop.example.com"},
			"api A 203.0.113.10 proxied", []string{"cloudflare.origin/203.0.113.10/api.example.com"}},
		"a delegation": {"a.sub A 203.0.113.10", "+ sub NS ns1.example.org.", []string{"cloudflare.names/delegation/a.sub.example.com"},
			"b.sub A 203.0.113.10", []string{"cloudflare.names/delegation/b.sub.example.com"}},
	} {
		z := zone(t, tc.zone)
		c := change(t, z, tc.change)
		z, c = z.With(c), z.Reverse(c)
		if got := keys(z, c); !slices.Equal(got, tc.left) {
			t.Errorf("%s: its reverse hits %q, want %q", name, got, tc.left)
		}
		z.Records = append(z.Records, line(t, tc.later))
		more := slices.DeleteFunc(keys(z, c), func(k string) bool { return slices.Contains(tc.left, k) })
		if !slices.Equal(more, tc.more) {
			t.Errorf("%s: %s adds %q, want %q", name, tc.later, more, tc.more)
		}
	}

	// What came to the name since keeps the old record off it, unlike what stood there beside it.
	const nine = "sub NS ns1.example.org.\nsub NS ns2.example.org.\nsub NS ns3.example.org.\nsub NS ns4.example.org.\nsub NS ns5.example.org.\n" +
		"sub NS ns6.example.org.\nsub NS ns7.example.org.\nsub NS ns8.example.org.\nsub NS ns9.example.org.\n"
	for name, tc := range map[string]struct{ zone, change, later, text string }{
		"a CNAME":                        {"www A 203.0.113.10", "- www A 203.0.113.10", "+ www CNAME web", "www.example.com has a CNAME record; delete it or change it first"},
		"a text that was elsewhere":      {`sub NS ns1.example.org.` + "\n" + `old TXT "text"`, "- sub NS ns1.example.org.", `old TXT "text" > sub TXT "text"`, "sub.example.com has a TXT record; delete it or change it first"},
		"an address beside a text":       {`sub NS ns1.example.org.` + "\n" + `sub TXT "text"`, "- sub NS ns1.example.org.", "+ sub A 203.0.113.10", "sub.example.com has an A record; delete it or change it first"},
		"name servers":                   {`sub TXT "text"`, `- sub TXT "text"`, "+ sub NS ns1.example.org.", "sub.example.com has an NS record; delete it or change it first"},
		"a tenth name server":            {nine + "sub NS ns0.example.org.", "- sub NS ns0.example.org.", "+ sub NS ns10.example.org.", "sub.example.com has 10 NS records already, and Cloudflare takes no more"},
		"the same record, made anew":     {"www A 203.0.113.10", "- www A 203.0.113.10", "+ www A 203.0.113.10", "the same record exists already"},
		"a neighbour that has its value": {"www A 203.0.113.10\nwww A 203.0.113.11", "- www A 203.0.113.10", "www A 203.0.113.11 > www A 203.0.113.10", "the same record exists already"},
	} {
		z := zone(t, tc.zone)
		c := change(t, z, tc.change)
		permitted(t, name, z, c)
		z, c = z.With(c), z.Reverse(c)
		later := change(t, z, tc.later)
		if later.Before == nil {
			later.After.ID = "later"
		}
		refusal(t, name, z.With(later), c, errcode.InvalidInput, "/name", tc.text)
	}

	// To take back a second address of a mail server leaves it the first one. Once that is gone, this is another harm.
	for _, tc := range []struct{ zone, later, want string }{
		{"@ MX 10 mail\nmail A 203.0.113.20", "mail A 203.0.113.20 > mail A 203.0.113.22", "cloudflare.mail/target-moved/example.com/mail.example.com"},
		{"@ MX 10 mail\nmail A 203.0.113.20", "- mail A 203.0.113.20", "cloudflare.mail/target-gone/example.com/mail.example.com"},
		{"@ MX 10 mail\nmail A 203.0.113.20\n* A 203.0.113.20 proxied", "- mail A 203.0.113.20", "cloudflare.mail/target-proxied/example.com/mail.example.com"},
	} {
		z := zone(t, tc.zone)
		c := change(t, z, "+ mail A 203.0.113.21")
		z, c = z.With(c), z.Reverse(c)
		if got, moved := keys(z, c), []string{"cloudflare.mail/target-moved/example.com/mail.example.com"}; !slices.Equal(got, moved) {
			t.Errorf("the reverse of a second address hits %q, want %q", got, moved)
		}
		if got := keys(z.With(change(t, z, tc.later)), c); !slices.Contains(got, tc.want) {
			t.Errorf("after %q it hits %q, want %q", tc.later, got, tc.want)
		}
	}

	// The proxy of one of two names shows nothing while the other shows the address, and does once that is proxied too.
	z := zone(t, "shop A 203.0.113.10\napi A 203.0.113.10")
	c := change(t, z, "shop A 203.0.113.10 > shop A 203.0.113.10 proxied")
	undo := z.Reverse(c)
	z = z.With(c)
	if got := keys(z, undo); got != nil {
		t.Errorf("the reverse of the proxy hits %q while another name shows the address", got)
	}
	z = z.With(change(t, z, "api A 203.0.113.10 > api A 203.0.113.10 proxied"))
	if got, want := keys(z, undo), []string{"cloudflare.origin/203.0.113.10/api.example.com", "cloudflare.origin/203.0.113.10/shop.example.com"}; !slices.Equal(got, want) {
		t.Errorf("the reverse of the proxy hits %q, want %q", got, want)
	}
}
