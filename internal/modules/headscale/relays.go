package headscale

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/headscale/hsapi"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
)

// relayList is where Tailscale publishes its public relays.
const relayList = "https://controlplane.tailscale.com/derpmap/default"

const (
	// ownRegions and lastRegion are the first and the last id of the regions that a network may give its own relays.
	ownRegions = 900
	lastRegion = 999
	noRelays   = "regions: {}\n"
)

var (
	relayCode = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9-]{0,31}$`)
	relayNode = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9.-]{0,63}$`)
	relayHost = lazyregexp.New(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	relayPin  = lazyregexp.New(`^sha256-raw:[0-9a-f]{64}$`)
)

// region is a region of relays. Tailscale's list has the same names with capitals, and the server reads this form from
// a file: JSON is YAML too.
type region struct {
	ID              int     `json:"regionid"`
	Code            string  `json:"regioncode"`
	Name            string  `json:"regionname"`
	Latitude        float64 `json:"latitude,omitempty"`
	Longitude       float64 `json:"longitude,omitempty"`
	Avoid           bool    `json:"avoid,omitempty"`
	NoMeasureNoHome bool    `json:"nomeasurenohome,omitempty"`
	Nodes           []node  `json:"nodes"`
}

// node is a relay of a region.
type node struct {
	Name      string `json:"name"`
	RegionID  int    `json:"regionid"`
	HostName  string `json:"hostname"`
	CertName  string `json:"certname,omitempty"`
	IPv4      string `json:"ipv4,omitempty"`
	IPv6      string `json:"ipv6,omitempty"`
	STUNPort  int    `json:"stunport,omitempty"`
	STUNOnly  bool   `json:"stunonly,omitempty"`
	DERPPort  int    `json:"derpport,omitempty"`
	CanPort80 bool   `json:"canport80,omitempty"`
}

// good reports whether each value of a relay has the form it must have.
func (n node) good(regionID int) bool {
	address := func(s string, is4 bool) bool {
		a, err := netip.ParseAddr(s)
		return s == "" || s == "none" || err == nil && a.Is4() == is4 && a.Zone() == ""
	}
	// A relay that has no name is called by its address, which may be one of IPv6.
	named := relayHost.MatchString(n.HostName) || n.HostName != "" && n.HostName != "none" && address(n.HostName, false)
	return n.RegionID == regionID && relayNode.MatchString(n.Name) && named &&
		(n.CertName == "" || relayPin.MatchString(n.CertName) || relayHost.MatchString(n.CertName)) &&
		address(n.IPv4, true) && address(n.IPv6, false) && n.STUNPort >= -1 && n.STUNPort <= 65535 && n.DERPPort >= 0 && n.DERPPort <= 65535
}

// relayTitle reports whether s can be the name of a region that people read.
func relayTitle(s string) bool {
	return s == hsapi.Line(s) && s != "" && utf8.RuneCountInString(s) <= 64
}

// relayRegions reads Tailscale's relay list and leaves out what does not have the form it must have. A list without a
// region is an error.
func relayRegions(list []byte) ([]region, error) {
	var said struct{ Regions map[string]region }
	if err := json.Unmarshal(list, &said); err != nil {
		return nil, errors.New("headscale: the relay list is not understood")
	}
	var out []region
	for key, r := range said.Regions {
		r.Nodes = slices.DeleteFunc(r.Nodes, func(n node) bool { return !n.good(r.ID) })
		if key == strconv.Itoa(r.ID) && r.ID > 0 && r.ID < ownRegions && relayCode.MatchString(r.Code) && relayTitle(r.Name) && len(r.Nodes) > 0 {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("headscale: the relay list holds no region")
	}
	slices.SortFunc(out, func(a, b region) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// ownRegion is a DERP server of the fleet as a region of its own.
func ownRegion(r wire.Relay) region {
	return region{ID: r.RegionID, Code: r.Code, Name: r.Name, Nodes: []node{{Name: strconv.Itoa(r.RegionID) + "a", RegionID: r.RegionID, HostName: r.HostName,
		CertName: r.CertName, IPv4: r.IPv4, IPv6: r.IPv6, STUNPort: 3478, DERPPort: 443}}}
}

// relayFile is the file that the server reads these regions from.
func relayFile(regions []region) (string, error) {
	if len(regions) == 0 {
		return noRelays, nil
	}
	var b strings.Builder
	b.WriteString("regions:\n")
	for _, r := range regions {
		line, err := json.Marshal(r)
		if err != nil {
			return "", err
		}
		b.WriteString("  " + strconv.Itoa(r.ID) + ": " + string(line) + "\n")
	}
	return b.String(), nil
}
