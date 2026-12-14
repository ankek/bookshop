//go:build !race

package api_test

// raceBuild is false in normal builds, where latency budgets are asserted.
const raceBuild = false
