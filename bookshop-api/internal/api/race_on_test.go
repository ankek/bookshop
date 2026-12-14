//go:build race

package api_test

// raceBuild is true when the test binary is built with -race. The race
// detector inflates DB-client and goroutine costs, so latency budgets are not
// representative of production and are logged but not asserted (A125).
const raceBuild = true
