//go:build !race

package perf

// raceBuild is false: latency budgets are asserted. See race_on_test.go.
const raceBuild = false
