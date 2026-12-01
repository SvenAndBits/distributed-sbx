// The fixture for packaging/third-party-notices_test.sh: one command per case,
// each linking local modules whose licence files the test controls.
module example.com/fixture

go 1.27.3

require (
	example.com/bare v0.0.0
	example.com/bsd4 v0.0.0
	example.com/commons v0.0.0
	example.com/gpl v0.0.0
	example.com/json v0.0.0
	example.com/permissive v0.0.0
	example.com/unknown v0.0.0
	example.com/unused v0.0.0
)

replace (
	example.com/bare => ./deps/bare
	example.com/bsd4 => ./deps/bsd4
	example.com/commons => ./deps/commons
	example.com/gpl => ./deps/gpl
	example.com/json => ./deps/json
	example.com/permissive => ./deps/permissive
	example.com/unknown => ./deps/unknown
	example.com/unused => ./deps/unused
)
