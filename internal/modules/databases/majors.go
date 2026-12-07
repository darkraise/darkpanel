package databases

import "strings"

// The engines the module runs.
const (
	EnginePostgres = "postgres"
	EngineMySQL    = "mysql"
)

// Major is one engine release series the module offers: the tag of the
// official image it runs and where that image keeps its data.
type Major struct {
	Engine  string
	Version string
	// DataPath is where the data volume is mounted. The official PostgreSQL
	// image stores data below /var/lib/postgresql from 18 on; a wrong target
	// would leave the data in an anonymous volume a recreate discards.
	DataPath string
	// EndOfSupport is the day upstream stops fixing the series.
	EndOfSupport string
}

// Image is the official image of the series, by its major tag.
func (m Major) Image() string { return m.Engine + ":" + m.Version }

const (
	pgDataPath    = "/var/lib/postgresql/data"
	pg18DataPath  = "/var/lib/postgresql"
	mysqlDataPath = "/var/lib/mysql"
)

// Majors are the series offered, oldest first for each engine. Support
// dates and Docker Hub tags were read on 2026-12-07 (postgresql.org
// versioning policy, MySQL's release model, endoflife.date and the official
// images' tag lists):
//
//   - PostgreSQL 15 is fixed until 2027-11-11, 16 until 2028-11-09, 17 until
//     2029-11-08, 18 until 2030-11-14 and 19, released 2026-11-19 with the
//     image postgres:19, until 2031-11-19. PostgreSQL 14 had its final
//     release on 2026-11-12 and is not offered.
//   - MySQL 8.4 LTS has premier support until 2029-04-30 (extended until
//     2032-04-30) and 9.7 LTS, released 2026-04-21 with the image mysql:9.7,
//     until 2031-04-30 (extended until 2034-04-30). Innovation releases
//     (9.6, 26.7, 26.10) are supported only until the next one and are not
//     offered.
var Majors = []Major{
	{EnginePostgres, "15", pgDataPath, "2027-11-11"},
	{EnginePostgres, "16", pgDataPath, "2028-11-09"},
	{EnginePostgres, "17", pgDataPath, "2029-11-08"},
	{EnginePostgres, "18", pg18DataPath, "2030-11-14"},
	{EnginePostgres, "19", pg18DataPath, "2031-11-19"},
	{EngineMySQL, "8.4", mysqlDataPath, "2029-04-30"},
	{EngineMySQL, "9.7", mysqlDataPath, "2031-04-30"},
}

func majorOf(engine, version string) (Major, bool) {
	for _, m := range Majors {
		if m.Engine == engine && m.Version == version {
			return m, true
		}
	}
	return Major{}, false
}

// offeredMajors lists an engine's versions for a refusal.
func offeredMajors(engine string) string {
	var out []string
	for _, m := range Majors {
		if m.Engine == engine {
			out = append(out, m.Version)
		}
	}
	return strings.Join(out, ", ")
}
