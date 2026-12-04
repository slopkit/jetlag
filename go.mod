module gitlab.techtailors.net/slopkit/jetlag

go 1.27

require (
	github.com/bkaznowski/epochd v0.8.1
	golang.org/x/sys v0.50.0
	gopkg.in/yaml.v3 v3.0.1
)

// The slopkit/epochd fork at the tag pinned in nix/epochd.json;
// scripts/epochd.sh checks it out. See docs/adr/2026-12-03-fork-epochd-adr.md.
replace github.com/bkaznowski/epochd => ./third_party/epochd
