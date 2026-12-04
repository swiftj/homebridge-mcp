// Package nodedist reads Node.js releases from the official distribution
// site (https://nodejs.org/dist/index.json) and the release schedule
// (https://raw.githubusercontent.com/nodejs/Release/main/schedule.json),
// for get_node_status and the Node.js preflight. Standard library only.
package nodedist

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// Defaults of Client.
const (
	DefaultDist     = "https://nodejs.org/dist"
	DefaultSchedule = "https://raw.githubusercontent.com/nodejs/Release/main/schedule.json"
	// CacheTTL is how long Releases and Schedule answers are reused.
	CacheTTL = 15 * time.Minute
	// maxBody bounds each response.
	maxBody = 8 << 20
)

// ErrNotFound is returned by Find when no release matches.
var ErrNotFound = errors.New("no such Node.js release")

// Client reads the Node.js release data. The zero value is ready to use;
// it is safe for concurrent use and caches answers for CacheTTL.
type Client struct {
	// Dist is the distribution base URL (index.json is read under it).
	Dist string
	// ScheduleURL is the schedule document's URL.
	ScheduleURL string
	// HTTP sends the requests; nil means a client with a 30 second timeout.
	HTTP *http.Client
	// Now is the clock for the cache; nil means time.Now.
	Now func() time.Time
}

// Release is one Node.js release from index.json.
type Release struct {
	// Version with its "v": "v22.11.0".
	Version string `json:"version"`
	// Date is the release date, "2024-10-29".
	Date string `json:"date"`
	// LTS is the LTS codename ("Jod"), "" when not an LTS release
	// (index.json has false there).
	LTS string `json:"lts"`
	// Modules is the native module ABI ("127"); a change means native
	// modules must be rebuilt.
	Modules string `json:"modules"`
	// Security marks a security release.
	Security bool `json:"security"`
}

// Line is one major release line from the schedule.
type Line struct {
	Major int
	// Codename is the LTS codename, "" for lines that are never LTS.
	Codename string
	// Start, LTS, Maintenance and End are the phase dates; LTS and
	// Maintenance are zero for lines that are never LTS.
	Start, LTS, Maintenance, End time.Time
}

// Releases returns every release, newest first (index.json's order,
// re-sorted by version so it does not depend on it). Entries that do not
// parse are skipped.
func (c *Client) Releases(ctx context.Context) ([]Release, error) {
	panic("not implemented")
}

// Schedule returns the release lines by major version ("v22" in the
// document becomes 22; entries like "v0.10" are skipped). Dates are
// "YYYY-MM-DD", taken as UTC midnight.
func (c *Client) Schedule(ctx context.Context) (map[int]Line, error) {
	panic("not implemented")
}

// Major returns the major version of "v22.11.0" or "22.11.0", or -1.
func Major(version string) int {
	panic("not implemented")
}

// LatestLTS returns the newest release that is LTS.
func LatestLTS(rels []Release) (Release, bool) {
	panic("not implemented")
}

// LatestInMajor returns the newest release of a major line.
func LatestInMajor(rels []Release, major int) (Release, bool) {
	panic("not implemented")
}

// Find resolves spec against rels: "lts" (newest LTS), "22" (newest
// 22.x), "22.11" (newest 22.11.x), "22.11.0" or "v22.11.0" (exactly that
// release). Anything else is an error; no match wraps ErrNotFound.
func Find(rels []Release, spec string) (Release, error) {
	panic("not implemented")
}
