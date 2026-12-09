package e2e

import (
	"testing"
)

func TestMockRequests(t *testing.T) {
	defer oko(t, "mock", "clear", "--all")

	oko(t, "open", base+"/mock.html")

	out := oko(t, "mock", "/api/teapot", "--status", "418", "--body", `{"teapot":true}`)
	must(t, out, "*/api/teapot", "status=418")

	res := oko(t, "eval", `() => window.runFetch('/api/teapot')`)
	must(t, res, `"status": 418`, `teapot`)

	// Another session's tab on the same profile is not mocked.
	defer oko(t, "--session", "mock-other", "done")
	oko(t, "--session", "mock-other", "open", base+"/mock.html")
	other := oko(t, "--session", "mock-other", "eval", `() => window.runFetch('/api/teapot')`)
	must(t, other, `"status": 404`)

	// Invalid statuses are refused up front.
	must(t, oko(t, "!", "mock", "/api/bad", "--status", "42"), "invalid --status")

	ls := oko(t, "mock", "ls")
	must(t, ls, "*/api/teapot", "hits=1")

	// Abort rule fails fetch with a network error.
	oko(t, "mock", "/api/boom", "--abort", "failed")
	res = oko(t, "eval", `() => window.runFetch('/api/boom')`)
	must(t, res, `"error"`)

	// --times 1 matches once, then falls through to real server (404 on fixture server).
	oko(t, "mock", "/api/once", "--status", "503", "--body", "busy", "--times", "1")
	res1 := oko(t, "eval", `() => window.runFetch('/api/once')`)
	must(t, res1, `"status": 503`, "busy")
	res2 := oko(t, "eval", `() => window.runFetch('/api/once')`)
	must(t, res2, `"status": 404`)

	// Clear stops intercepting.
	clr := oko(t, "mock", "clear")
	must(t, clr, "cleared 3 mock(s)")
	res3 := oko(t, "eval", `() => window.runFetch('/api/teapot')`)
	must(t, res3, `"status": 404`)
}
