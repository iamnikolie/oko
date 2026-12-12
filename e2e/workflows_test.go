package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func workflowFile(t *testing.T, data string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "flow.json")
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func replayHere(t *testing.T, steps string) string {
	return workflowFile(t, `{"url":"`+base+`/actions.html","version":1,"steps":[`+steps+`]}`)
}

func TestWorkflowReplayClick(t *testing.T) {
	oko(t, "open", base+"/actions.html")
	oko(t, "eval", `()=>{document.body.innerHTML='<div style="padding:80px"><button id="a" style="width:160px">One</button><button id="b" style="width:160px">Two</button></div>';window.hits=[];a.onmouseenter=()=>a.parentNode.prepend(b);document.onclick=e=>hits.push(e.target.id)}`)
	oko(t, "hover", "#b")
	file := replayHere(t, `{"action":"click","tag":"button","selectors":["#a"],"path":"/actions.html"}`)
	r := actionJSON(t, false, "replay", file, "--here")
	if got := strings.TrimSpace(oko(t, "eval", "hits.join(',')")); got != "a" {
		t.Fatal(got)
	}
	if r["passed"] != true || r["results"] == nil {
		t.Fatal(r)
	}
}

func TestWorkflowReplayFailure(t *testing.T) {
	oko(t, "open", base+"/actions.html")
	oko(t, "eval", `()=>{customer.oninput=()=>setTimeout(()=>customer.value='reverted',60)}`)
	file := replayHere(t, `{"action":"fill","param":"name","tag":"input","selectors":["#customer"],"path":"/actions.html"},{"action":"check","tag":"input","selectors":["#priority"],"path":"/actions.html"}`)
	r := actionJSON(t, true, "replay", file, "--here", "--set", "name=Mira")
	if r["failed_step"] != float64(1) || r["passed"] != false {
		t.Fatal(r)
	}
	must(t, oko(t, "eval", "priority.checked"), "false")
}

func TestWorkflowFreshExpect(t *testing.T) {
	oko(t, "open", base+"/actions.html")
	file := replayHere(t, `{"action":"click","tag":"button","selectors":["#s"],"path":"/actions.html","expect":"Saved"}`)
	oko(t, "eval", `()=>{document.body.innerHTML='<button id="s">Idle</button><p>Saved</p>'}`)
	actionJSON(t, true, "replay", file, "--here", "--timeout", "850ms")
	oko(t, "eval", `()=>{let note=document.querySelector('p');note.textContent='';s.onclick=()=>{note.textContent='Saved';setTimeout(()=>note.textContent='',80)}}`)
	actionJSON(t, false, "replay", file, "--here", "--timeout", "2s")
}

func TestWorkflowRecordNative(t *testing.T) {
	oko(t, "open", base+"/actions.html")
	oko(t, "eval", `()=>{document.body.innerHTML='<select id="fruit"><option>A</option><option>B</option></select><input id="day" type="date"><button id="ok">OK</button>'}`)
	file := filepath.Join(t.TempDir(), "capture.json")
	oko(t, "record", "start", "--actions", "--native-selects")
	oko(t, "fill", "#fruit", "B")
	oko(t, "fill", "#day", "2026-01-02")
	oko(t, "click", "#ok")
	oko(t, "record", "stop", "-o", file)
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var flow struct {
		Steps []struct{ Action, Param string }
	}
	if err := json.Unmarshal(data, &flow); err != nil || len(flow.Steps) != 3 || flow.Steps[0].Action != "select" || flow.Steps[1].Param != "day" || strings.Contains(string(data), "2026-01-02") {
		t.Fatalf("invalid capture %s", data)
	}
}

func TestWorkflowBatch(t *testing.T) {
	oko(t, "open", base+"/actions.html")
	steps := `[{"action":"fill","target":"#customer","value":"Mira"},{"action":"click","target":"#review","wait_text":"Ready for Mira"},{"action":"wait","text":"Ready for Mira"},{"action":"snap","max":3}]`
	c := exec.Command(bin, "batch", "-")
	c.Stdin = strings.NewReader(steps)
	b, err := c.Output()
	var rep struct {
		Passed  bool
		Results []map[string]any
	}
	if err != nil || json.Unmarshal(b, &rep) != nil || !rep.Passed || len(rep.Results) != 4 || rep.Results[3]["snapshot"] == nil {
		t.Fatalf("batch: %v %s", err, b)
	}
	must(t, oko(t, "text", "output"), "Ready for Mira")
	for _, bad := range []string{`{"action":"click","target":"#review","typo":1}`, `{"action":"press","value":"InvalidKey"}`} {
		actionJSON(t, true, "batch", workflowFile(t, `[{"action":"click","target":"#priority"},`+bad+`]`))
		must(t, oko(t, "eval", "priority.checked"), "false")
	}
	r := actionJSON(t, true, "batch", workflowFile(t, `[{"action":"click","target":"#missing"},{"action":"click","target":"#priority"}]`))
	if r["failed_step"] != float64(1) {
		t.Fatal(r)
	}
	must(t, oko(t, "eval", "priority.checked"), "false")
}

func TestWorkflowSnapshotDiff(t *testing.T) {
	oko(t, "open", base+"/signals.html")
	s := oko(t, "snap")
	details := ref(t, s, `button "Details"`)
	oko(t, "click", details)
	diff := oko(t, "snap", "--diff")
	must(t, diff, "expanded", "Extra link")
	mustNot(t, diff, "New product")
	must(t, oko(t, "snap", "--diff"), "no changes")
	oko(t, "eval", `()=>{document.querySelector('a').remove()}`)
	must(t, oko(t, "snap", "--diff"), "- [")
	oko(t, "reload")
	r := actionJSON(t, false, "snap", "--diff")
	if r["baseline"] != true {
		t.Fatal(r)
	}
}

func TestWorkflowSnapshotPages(t *testing.T) {
	oko(t, "open", base+"/frames.html?"+alt)
	r := actionJSON(t, false, "snap", "--offset", "2", "--max", "1")
	if r["next_offset"] != float64(3) {
		t.Fatal(r)
	}
	must(t, oko(t, "snap", "--offset", "3", "--max", "1"), "Pay")
	oko(t, "open", base+"/signals.html")
	oko(t, "eval", `()=>{document.body.innerHTML=Array.from({length:5101},(_,i)=>'<button>Row '+i+'</button>').join('')}`)
	s := oko(t, "snap", "--offset", "5000", "--max", "101")
	must(t, s, "Row 5000", "Row 5100")
	mustNot(t, s, "incomplete scan")
	oko(t, "!", "snap", "--offset", "-1")
}

func TestWorkflowNoClick(t *testing.T) {
	oko(t, "open", base+"/actions.html")
	oko(t, "eval", `()=>{review.onmousedown=()=>review.remove()}`)
	f := replayHere(t, `{"action":"click","tag":"button","selectors":["#review"],"path":"/actions.html"},{"action":"check","tag":"input","selectors":["#priority"],"path":"/actions.html"}`)
	r := actionJSON(t, true, "replay", f, "--here")
	if r["failed_step"] != float64(1) {
		t.Fatal(r)
	}
	must(t, oko(t, "eval", "priority.checked"), "false")
}

func TestWorkflowBatchNavigation(t *testing.T) {
	for _, site := range []string{base, alt} {
		oko(t, "open", base+"/actions.html")
		oko(t, "eval", `()=>{document.body.innerHTML='<a href="`+site+`/actions.html" id="link">Continue</a>'}`)
		f := workflowFile(t, `[{"action":"click","target":"#link"},{"action":"click","target":"#priority"}]`)
		r := actionJSON(t, site == alt, "batch", f)
		if site == alt && r["failed_step"] != float64(1) {
			t.Fatal(r)
		}
		must(t, oko(t, "eval", "priority.checked"), strconv.FormatBool(site == base))
	}
}

func TestWorkflowHoverFeedback(t *testing.T) {
	oko(t, "open", base+"/actions.html")
	oko(t, "hover", "#priority")
	oko(t, "eval", `()=>{review.onmouseenter=()=>document.querySelector("output").textContent="Saved"}`)
	f := replayHere(t, `{"action":"click","tag":"button","selectors":["#review"],"path":"/actions.html","expect":"Saved"}`)
	r := actionJSON(t, true, "replay", f, "--here", "--timeout", "1s")
	must(t, oko(t, "text", "output"), "Saved")
	if r["failed_step"] != float64(1) {
		t.Fatal(r)
	}
}

func TestWorkflowSnapshotScope(t *testing.T) {
	oko(t, "open", base+"/actions.html")
	oko(t, "snap", "--text")
	oko(t, "snap", "--text", "--max", "2")
	oko(t, "eval", `()=>{document.title="Order status";document.querySelector("output").textContent="Pending"}`)
	must(t, oko(t, "snap", "--text", "--diff"), "Order status", "Pending")
	r := actionJSON(t, false, "snap", "--text", "--diff")
	if c, ok := r["changes"].([]any); !ok || len(c) != 0 {
		t.Fatal(r)
	}
	r = actionJSON(t, false, "snap", "--text", "--diff", "--max", "2")
	if r["baseline"] != nil || r["next_offset"] != float64(2) {
		t.Fatal(r)
	}
}

func TestWorkflowBatchKeyboard(t *testing.T) {
	oko(t, "open", base+"/actions.html")
	f := workflowFile(t, `[{"action":"type","target":"#customer","value":"Ana"},{"action":"press","value":"Enter","wait_text":"Ready for Ana"}]`)
	r := actionJSON(t, false, "batch", f)
	if r["passed"] != true {
		t.Fatal(r)
	}
	must(t, oko(t, "text", "output"), "Ready for Ana")
	oko(t, "eval", `()=>{customer.onbeforeinput=e=>e.preventDefault()}`)
	r = actionJSON(t, true, "batch", f)
	if r["failed_step"] != float64(1) {
		t.Fatal(r)
	}
}

func TestWorkflowReplayAlternative(t *testing.T) {
	oko(t, "open", base+"/actions.html")
	f := replayHere(t, `{"action":"check","tag":"input","selectors":["[","#priority"],"path":"/actions.html"}`)
	r := actionJSON(t, false, "replay", f, "--here")
	if r["alternatives"].(map[string]any)["1"] != "#priority" {
		t.Fatal(r)
	}
	must(t, oko(t, "eval", "priority.checked"), "true")
}
