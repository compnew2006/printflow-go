//go:build printflow_testcost

package auth

// Test-only build tag: the scenario suite builds the real server
// binary with -tags printflow_testcost so its subprocess hashes at
// bcrypt MinCost instead of production cost 12 (each scenario
// bootstraps, changes passwords and logs in several times; at cost
// 12 the cmd/server package alone took 582.9s locally, at the edge
// of go test's 10-minute timeout). A production build never sets
// this tag, so the shipped binary always hashes at cost 12 —
// pinned by the auth package tests.
func init() {
	bcryptCost = 4 // bcrypt.MinCost
}
