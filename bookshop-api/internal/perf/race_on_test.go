//go:build race

package perf

// raceBuild is true when the test binary is built with -race. The race
// detector inflates DB-client and allocation costs (about 3.5x here), so
// latency budgets are logged but not asserted in that build; the non-race run
// asserts them (same rule as internal/api, A125).
const raceBuild = true
