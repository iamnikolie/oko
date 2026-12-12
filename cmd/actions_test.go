package cmd

import (
	"strings"
	"testing"
)

func TestActionRecording(t *testing.T) {
	u, err := actionURL("https://example.test/flow?discard=1#ignore")
	if err != nil || u.String() != "https://example.test/flow" {
		t.Fatal(u, err)
	}
	flow := actionFlow{Version: 1, URL: u.String()}
	step := actionStep{Param: "customer", Action: "fill", Selectors: []string{"#a"}, Tag: "input", Path: "/flow"}
	flow.add(step)
	flow.add(step)
	step.Selectors = []string{"#b"}
	flow.add(step)
	if len(flow.Steps) != 2 || flow.Steps[1].Param != "customer_2" {
		t.Fatal(flow)
	}
	if e := flow.validate(); e != nil {
		t.Fatal(e)
	}
	skill, e := exportActions(flow, "skill")
	if e != nil || !strings.Contains(skill, "customer_2=VALUE") {
		t.Fatal(skill, e)
	}
	flow.Steps[0].Param = "bad value"
	if flow.validate() == nil {
		t.Fatal("invalid param allowed")
	}
	for _, bad := range []string{"file:///a", "javascript:alert(1)", "https://user:pass@example.com/"} {
		if _, e := actionURL(bad); e == nil {
			t.Fatal(bad)
		}
	}
}
