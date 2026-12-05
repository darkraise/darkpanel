package platform

// ToolPins are the host programs the agent downloads itself, each pinned to
// one upstream release. The restic sums are those of the release's
// SHA256SUMS, whose signature was checked against upstream's release key
// (fingerprint CF8F18F2844575973F79D4E191A6868BD3F7A907); BinarySHA256 is the
// sum of the decompressed program.
var ToolPins = map[string]ToolPin{
	"restic": {
		Version: "0.20.0",
		BaseURL: "https://github.com/restic/restic/releases/download/v0.20.0/",
		Assets: map[string]ToolAsset{
			"amd64": {
				Name:         "restic_0.20.0_linux_amd64.bz2",
				SHA256:       "0ccd9fa7885074a24603b051e01bf9bd8b5e45d6a1791e9d9887e9e9372107f7",
				BinarySHA256: "c109579d3a1a4d26094bef5400ac5645fceb1043414c05f51b8fb48272001c72",
			},
			"arm64": {
				Name:         "restic_0.20.0_linux_arm64.bz2",
				SHA256:       "1188daded239bccb5952a01d2ad33e77a0d3dc34f9d9fc1e7fdda618d44938ef",
				BinarySHA256: "763416877dfa22cd26ac032b9cf45ea3f3363c6dad1070fa97044e4b7cf90e7b",
			},
		},
	},
}

// ToolPin is one tool's pinned release; an asset's URL is BaseURL followed
// by its Name.
type ToolPin struct {
	Version string
	BaseURL string
	Assets  map[string]ToolAsset // by GOARCH
}

// ToolAsset is one architecture's bzip2-compressed program.
type ToolAsset struct {
	Name         string
	SHA256       string // of the compressed asset
	BinarySHA256 string // of the decompressed program
}
