package records

// Zone is a zone with its records.
type Zone struct {
	Name, Status, Type string // as Cloudflare answers them
	Paused             bool   // Cloudflare answers for the zone, but proxies nothing
	Records            []Record
	Total              int // how many records it holds, which can be more than Records has
}
