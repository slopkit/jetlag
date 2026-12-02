module gitlab.techtailors.net/slopkit/jetlag

go 1.27

require (
	github.com/bkaznowski/epochd v0.8.1
	golang.org/x/sys v0.50.0
	gopkg.in/yaml.v3 v3.0.1
)

// The pinned epochd with our patches applied; scripts/epochd.sh creates it.
// See docs/adr/2026-12-02-patch-epochd-adr.md.
replace github.com/bkaznowski/epochd => ./third_party/epochd
