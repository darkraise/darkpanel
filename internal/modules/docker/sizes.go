package docker

import "strconv"

// sizeText is n bytes in the largest binary unit that leaves at least one, with
// one decimal place unless it is a whole number of them.
func sizeText(n int64) string {
	units := []string{"bytes", "KiB", "MiB", "GiB", "TiB"}
	size, at := float64(n), 0
	for size >= 1024 && at < len(units)-1 {
		size, at = size/1024, at+1
	}
	places := 1
	if size == float64(int64(size)) {
		places = 0
	}
	return strconv.FormatFloat(size, 'f', places, 64) + " " + units[at]
}
