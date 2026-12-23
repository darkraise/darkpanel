package cloudflare

import "time"

// ZoneView is one domain of the connected account.
type ZoneView struct {
	ID       string `json:"id" jsonschema_description:"The domain's id at Cloudflare."`
	Name     string `json:"name" jsonschema_description:"The domain's name; an international one in Punycode, as in the names of its records."`
	Status   string `json:"status" jsonschema_description:"Cloudflare's word for the domain's state: initializing, pending, active or moved."`
	Type     string `json:"type" jsonschema_description:"Who answers for the domain: full is Cloudflare alone; partial, secondary and internal are others."`
	Paused   bool   `json:"paused" jsonschema_description:"Cloudflare answers for the domain, but proxies none of its records."`
	Editable bool   `json:"editable" jsonschema_description:"Whether records of the domain can be changed here."`
	Reason   string `json:"reason" jsonschema_description:"Why they cannot: status, partial, secondary or internal, and from cloudflare.record.list also large (more than 5,000 records) or names (it is not known which names Darkpanel uses itself). Empty when they can."`
}

// ZoneListInput is the input of cloudflare.zone.list.
type ZoneListInput struct{}

// ZoneList is the output of cloudflare.zone.list.
type ZoneList struct {
	Zones  []ZoneView `json:"zones" jsonschema_description:"The domains the token may read, in the order of their names."`
	ReadAt time.Time  `json:"readAt" jsonschema_description:"When Cloudflare answered."`
}

// ZoneInput names one domain.
type ZoneInput struct {
	Zone string `json:"zone" jsonschema:"minLength=1" jsonschema_description:"The domain: its name or its id at Cloudflare."`
}

// ZoneDetails is the output of cloudflare.zone.get.
type ZoneDetails struct {
	Zone        ZoneView       `json:"zone" jsonschema_description:"The domain."`
	NameServers []string       `json:"nameServers" jsonschema_description:"The name servers Cloudflare gave the domain."`
	Records     *int           `json:"records" jsonschema:"nullable" jsonschema_description:"How many records the domain holds; null when that could not be read."`
	Quota       *int           `json:"quota" jsonschema:"nullable" jsonschema_description:"How many it may hold; null when that is not known."`
	DNSSEC      string         `json:"dnssec" jsonschema_description:"The state of DNSSEC: active, pending, pending-disabled, disabled, error or unknown."`
	Changes     []RecordChange `json:"changes" jsonschema_description:"The 10 newest changes of the domain's records made here, newest first, those of tunnel host names included."`
	ReadAt      time.Time      `json:"readAt" jsonschema_description:"When Cloudflare answered."`
}

// RecordChange is a change of a DNS record made here.
type RecordChange struct {
	ChangeID string    `json:"changeId" jsonschema_description:"The change's id."`
	Kind     string    `json:"kind" jsonschema:"enum=create,enum=update,enum=delete" jsonschema_description:"What it does to the record."`
	Type     string    `json:"type" jsonschema_description:"The kind of the record, such as A."`
	Name     string    `json:"name" jsonschema_description:"The record's name after the change, or before its deletion."`
	State    string    `json:"state" jsonschema_description:"The state of the change."`
	At       time.Time `json:"at" jsonschema_description:"When it was made."`
}

// RecordListInput is the input of cloudflare.record.list.
type RecordListInput struct {
	Zone string `json:"zone" jsonschema:"minLength=1" jsonschema_description:"The domain: its name or its id at Cloudflare."`
	Name string `json:"name,omitempty" jsonschema_description:"Only the records of this full name."`
	Type string `json:"type,omitempty" jsonschema_description:"Only the records of this kind, such as A."`
}

// RecordList is the output of cloudflare.record.list.
type RecordList struct {
	Zone      ZoneView     `json:"zone" jsonschema_description:"The domain."`
	Records   []RecordView `json:"records" jsonschema_description:"Its records in the order of their names, at most 5,000."`
	Total     int          `json:"total" jsonschema_description:"How many records the domain holds."`
	Truncated bool         `json:"truncated" jsonschema_description:"The domain holds more records than were read."`
	ReadAt    time.Time    `json:"readAt" jsonschema_description:"When Cloudflare answered."`
}

// RecordView is one DNS record. Its texts are as Cloudflare sent them.
type RecordView struct {
	ID           string      `json:"id" jsonschema_description:"The record's id at Cloudflare."`
	Type         string      `json:"type" jsonschema_description:"Its kind, such as A."`
	Name         string      `json:"name" jsonschema_description:"Its full name."`
	Content      string      `json:"content" jsonschema_description:"Its value as text. That of a TXT record is quoted strings."`
	Priority     *int        `json:"priority" jsonschema:"nullable" jsonschema_description:"The priority of an MX, SRV or URI record."`
	Weight       *int        `json:"weight" jsonschema:"nullable" jsonschema_description:"The weight of an SRV record."`
	Port         *int        `json:"port" jsonschema:"nullable" jsonschema_description:"The port of an SRV record."`
	Target       string      `json:"target" jsonschema_description:"The host of an SRV record."`
	Flags        *int        `json:"flags" jsonschema:"nullable" jsonschema_description:"The flags of a CAA record."`
	Tag          string      `json:"tag" jsonschema_description:"The tag of a CAA record."`
	Value        string      `json:"value" jsonschema_description:"The value of a CAA record."`
	TTL          int         `json:"ttl" jsonschema_description:"How many seconds resolvers may keep it; 1 is automatic."`
	Proxied      bool        `json:"proxied" jsonschema_description:"Whether the record asks for Cloudflare's proxy."`
	ThroughProxy bool        `json:"throughProxy" jsonschema_description:"Whether visitors of the name pass the proxy now: a paused domain proxies nothing, and one proxied record is enough for all addresses of its name."`
	Proxiable    bool        `json:"proxiable" jsonschema_description:"Whether Cloudflare can proxy the value the record has."`
	Comment      string      `json:"comment" jsonschema_description:"The comment, without the mark that Darkpanel puts on its own records."`
	ChangeID     string      `json:"changeId" jsonschema_description:"The change that made the record here; empty when none did."`
	HiddenBy     string      `json:"hiddenBy" jsonschema_description:"The delegated name whose name servers answer instead of this record; empty when none does."`
	CreatedOn    time.Time   `json:"createdOn" jsonschema_description:"When it was made."`
	ModifiedOn   time.Time   `json:"modifiedOn" jsonschema_description:"When it was changed last."`
	Lock         *RecordLock `json:"lock" jsonschema:"nullable" jsonschema_description:"Why the record cannot be changed here; null when it can."`
}

// RecordLock is why a record cannot be changed here.
type RecordLock struct {
	Scope     string `json:"scope" jsonschema:"enum=all,enum=value" jsonschema_description:"all: nothing of it; value: not its value, name or proxy, nor may it be deleted, while its TTL and comment can be changed."`
	Reason    string `json:"reason" jsonschema_description:"The reason, and what helps."`
	Page      string `json:"page" jsonschema_description:"The path of the page that manages the record; empty when none does."`
	PageTitle string `json:"pageTitle" jsonschema_description:"That page's title."`
}

// ZoneExport is the output of cloudflare.zone.export.
type ZoneExport struct {
	Zone   ZoneView  `json:"zone" jsonschema_description:"The domain."`
	Text   string    `json:"text" jsonschema_description:"Its records as a BIND zone file, without the SOA record and the domain's own NS records."`
	ReadAt time.Time `json:"readAt" jsonschema_description:"When Cloudflare answered."`
}
