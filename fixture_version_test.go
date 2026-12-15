package vortex

import "github.com/fclairamb/vortex-go/internal/edition"

// fixtureVersion is the upstream release whose fixtures the tests read. It is the release the
// edition table was generated from, which TestUpstreamInPlace keeps equal to .vortex-version,
// so a version bump changes no test.
const fixtureVersion = edition.Version

// fixtureDir holds the fixtures of fixtureVersion, with a trailing slash.
const fixtureDir = "testdata/fixtures/" + fixtureVersion + "/"
