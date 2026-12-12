package e2e

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func actionJSON(t *testing.T, fail bool, args ...string) map[string]any {
	t.Helper()
	c := exec.Command(bin, append([]string{"--json"}, args...)...)
	out, err := c.Output()
	var r map[string]any
	if (err != nil) != fail || json.Unmarshal(out, &r) != nil || r == nil {
		t.Fatalf("%v: %v, stdout %.500s", args, err, out)
	}
	return r
}

func TestReliableClick(t *testing.T) {
	oko(t, "open", base+"/reliable.html")
	oko(t, "eval", "() => { setTimeout(()=>{row.prepend(other);target.disabled=false},450) }")
	oko(t, "click", "#target", "--trace", "--timeout", "3s")
	must(t, oko(t, "eval", "hits.join(',')"), "target")
}

func TestReliableEdit(t *testing.T) {
	oko(t, "open", base+"/reliable.html")
	oko(t, "eval", "() => {first.focus(); first.setSelectionRange(3,3)}")
	for _, pair := range [][2]string{{"disabled", "abc"}, {"plain", "abc"}, {"readonly", "abc"}, {"short", "abcdef"}, {"box", "true"}, {"radio", "false"}, {"day", "bad"}, {"pick", "B"}} {
		t.Run(pair[0], func(t *testing.T) { oko(t, "!", "fill", "#"+pair[0], pair[1]) })
	}
	must(t, oko(t, "fill", "#scale", "99"), "normalized")
	if got := strings.TrimSpace(oko(t, "eval", "first.value")); got != "old" {
		t.Fatal(got)
	}
}

func TestReliableSubmit(t *testing.T) {
	oko(t, "open", base+"/reliable.html")
	oko(t, "eval", "()=>{field.oninput=()=>first.focus()}")
	r := actionJSON(t, true, "type", "abc", "--into", "#field", "--submit")
	if r["dispatch"] != "unsent" || r["input"] != "inserted" {
		t.Fatal(r)
	}
	must(t, oko(t, "eval", "submits.join(',')"), "0,0")
	oko(t, "eval", "()=>{field.oninput=null}")
	r = actionJSON(t, false, "type", "z", "--into", "#field", "--submit", "--wait-text", "Submission done", "--trace", "--timeout", "2s")
	if r["dispatch"] != "sent" || r["trace"] == nil {
		t.Fatal(r)
	}
	oko(t, "press", "Enter", "--wait-text", "Submission done", "--timeout", "2s")
	must(t, oko(t, "eval", "submits.join(',')"), "0,2")
}

func TestReliableWait(t *testing.T) {
	oko(t, "open", base+"/reliable.html")
	oko(t, "eval", "()=>{setTimeout(()=>result.textContent='Ready now',300)}")
	oko(t, "wait", "--text", "Ready now", "--timeout", "1s")
	oko(t, "!", "wait", "--gone", "[")
	oko(t, "wait", "--gone", "#missing")
	start := time.Now()
	actionJSON(t, true, "wait", "#missing", "--timeout", "450ms")
	if time.Since(start) < 400*time.Millisecond {
		t.Fatal("shortened deadline")
	}
	oko(t, "click", "#again", "--wait-text", "Already saved", "--timeout", "1s")
}

func TestReliableJSON(t *testing.T) {
	oko(t, "open", base+"/signals.html")
	for _, args := range [][]string{{"fill", "#email", "a@b.c"}, {"click", "text=Save"}, {"press", "Tab"}, {"wait", "#email"}, {"hover", "#email"}, {"scroll", "top"}, {"text"}, {"html"}, {"shot"}} {
		actionJSON(t, false, args...)
	}
	edited := actionJSON(t, false, "fill", "#email", "new@example.test")
	data, _ := json.Marshal(edited)
	if edited["changes"] == nil || strings.Contains(string(data), "new@example.test") {
		t.Fatalf("missing or unmasked change: %s", data)
	}
	actionJSON(t, true, "click", "#missing")
	actionJSON(t, true, "wait", "--gone", "[")
	r := actionJSON(t, false, "type", "private-test-value", "--into", "#email", "--no-diff")
	if r["changes"] != nil || r["action"] != "type" {
		t.Fatal(r)
	}
	for _, args := range [][]string{{"click", "text=Details", "--snap"}, {"click", "text=Details", "--trace", "--snap"}} {
		r := actionJSON(t, false, args...)
		if r["snapshot"] == nil {
			t.Fatal(r)
		}
	}
}

func TestReliableSignals(t *testing.T) {
	oko(t, "open", base+"/signals.html")
	oko(t, "fill", "#email", "a@b.c")
	must(t, oko(t, "click", "text=Save"), "Saved!")
	time.Sleep(400 * time.Millisecond)
	mustNot(t, oko(t, "snap"), "Saved!")
	mustNot(t, oko(t, "click", "text=Details", "--snap"), "Saved!")
}

func TestReliableFrames(t *testing.T) {
	oko(t, "open", base+"/frames.html?"+alt)
	oko(t, "eval", "async()=>{const f=document.querySelector('iframe').cloneNode();f.title='Second'; await new Promise(resolve=>{f.onload=resolve;document.body.appendChild(f)})}")
	r := actionJSON(t, false, "snap", "--max", "1")
	if r["truncated"] != float64(6) || r["frames"] == nil {
		t.Fatal(r)
	}
	s := oko(t, "snap")
	must(t, s, "[f2e")
	oko(t, "eval", "()=>{document.querySelector('iframe').hidden=true}")
	s = oko(t, "snap")
	must(t, s, "-- frame f2")
	oko(t, "fill", ref(t, s, "Card number"), "trial")
	oko(t, "click", ref(t, s, "button \"Pay\""), "--wait-text", "paid trial", "--timeout", "2s")
	oko(t, "eval", "()=>{document.querySelectorAll('iframe')[1].style.marginTop='3000px'}")
	mustNot(t, oko(t, "snap", "--viewport"), "Card number")
	oko(t, "eval", "()=>{let d=document.createElement('dialog');document.body.append(d);d.showModal()}")
	mustNot(t, oko(t, "snap"), "Card number")
}

func TestReliableRefLifetime(t *testing.T) {
	oko(t, "open", base+"/signals.html")
	prev := ref(t, oko(t, "snap"), "textbox")
	oko(t, "eval", "()=>{document.body.innerHTML='<button>New</button>';window.__okoSeq=0}")
	next := ref(t, oko(t, "snap"), "button")
	if prev == next {
		t.Fatal("counter went backwards")
	}
	must(t, oko(t, "eval", "window.__okoRefs.size"), "1")
	oko(t, "eval", "()=>{document.body.innerHTML='<button>X</button>'.repeat(5101)}")
	r := actionJSON(t, false, "snap", "--max", "1")
	if r["incomplete"] != true {
		t.Fatal(r)
	}
}

func TestReliableKeyboardTrace(t *testing.T) {
	srv, subs := startClickTraceServer(t)
	oko(t, "open", srv+"/reliable.html")
	oko(t, "eval", `()=>{document.forms[1].onsubmit=e=>{e.preventDefault();fetch('/api/submit-422',{method:'POST'})};field.focus()}`)
	msg := oko(t, "!", "press", "Enter", "--trace", "--wait-text", "Success", "--timeout", "850ms")
	must(t, msg, "dispatch: sent", "wait: timeout", "422")
	if subs.Load() != 1 {
		t.Fatal(subs.Load())
	}
	oko(t, "eval", `()=>{document.forms[1].onsubmit=e=>{e.preventDefault();location.href='/article.html'}}`)
	must(t, oko(t, "type", "go", "--into", "#field", "--submit", "--wait-url", "/article.html", "--timeout", "3s"), "wait: ok")
	oko(t, "!", "type", "abc", "--trace")
	oko(t, "!", "press", "Tab", "Enter", "--wait-text", "abc")
}

func TestReliableHistory(t *testing.T) {
	oko(t, "open", base+"/signals.html")
	oko(t, "eval", `()=>{document.body.innerHTML='<button>A</button>'}`)
	oko(t, "snap")
	oko(t, "open", base+"/article.html")
	oko(t, "eval", `()=>{document.body.innerHTML='<button>B</button>'}`)
	b := ref(t, oko(t, "snap"), "button")
	oko(t, "back")
	oko(t, "snap")
	oko(t, "eval", `()=>{document.body.insertAdjacentHTML('beforeend','<button>New A</button>')}`)
	if ref(t, oko(t, "snap"), "New A") == b {
		t.Fatal("B ref reused")
	}
	oko(t, "!", "text", b)
}

func TestReliableParallelRefs(t *testing.T) {
	names := []string{"ref-one", "ref-two"}
	cmds := make([]*exec.Cmd, len(names))
	for i, name := range names {
		as(t, name, "open", base+"/signals.html")
		as(t, name, "eval", `()=>{document.body.innerHTML='<button>Before</button>'.repeat(1801)}`)
		cmds[i] = exec.Command(bin, "--session", name, "snap", "--max", "1")
		cmds[i].Stdout = &strings.Builder{}
	}
	for _, c := range cmds {
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Fatal(err)
		}
		old := ref(t, c.Stdout.(*strings.Builder).String(), "Before")
		as(t, names[i], "open", base+"/form.html")
		as(t, names[i], "snap")
		as(t, names[i], "!", "text", old)
		as(t, names[i], "close")
	}
}

func TestReliableModal(t *testing.T) {
	oko(t, "open", base+"/reliable.html")
	oko(t, "eval", `()=>{document.body.innerHTML='<button>Update</button><dialog><button>Update</button></dialog>';const d=document.querySelector('dialog');d.onclick=()=>document.title="Modal";d.showModal()}`)
	oko(t, "click", "text=Update", "--timeout", "2s")
	must(t, oko(t, "eval", "document.title"), "Modal")
}

func TestReliableControlledFields(t *testing.T) {
	oko(t, "open", base+"/reliable.html")
	oko(t, "eval", `()=>{field.oninput=()=>setTimeout(()=>field.value='reverted',50)}`)
	must(t, oko(t, "!", "fill", "#field", "abcdef"), "did not retain")
	oko(t, "eval", `()=>{field.oninput=()=>field.value='('+field.value+')'}`)
	if r := actionJSON(t, false, "fill", "#field", "123"); r["value_status"] != "formatted" {
		t.Fatal(r)
	}
	// Masks, grouping and case changes keep the value; truncation does not.
	for _, c := range []struct{ fmt, in string }{
		{`v=>v.replace(/^(\d\d)(\d\d)$/,'$1/$2')`, "1225"},
		{`v=>'$'+Number(v).toLocaleString('en-US',{minimumFractionDigits:2})`, "1234"},
		{`v=>v.toUpperCase()`, "ab12"},
	} {
		oko(t, "eval", `()=>{const f=`+c.fmt+`;field.oninput=()=>field.value=f(field.value)}`)
		if r := actionJSON(t, false, "fill", "#field", c.in); r["value_status"] != "formatted" {
			t.Fatal(c.in, r)
		}
	}
	oko(t, "eval", `()=>{field.oninput=()=>field.value=field.value.slice(0,3)}`)
	must(t, oko(t, "!", "fill", "#field", "abcdef"), "did not retain")
	oko(t, "eval", `()=>{field.oninput=null;field.onfocus=()=>first.focus(); first.focus()}`)
	oko(t, "!", "type", "xyz", "--into", "#field", "--submit")
	oko(t, "!", "type", "1234", "--into", "#short", "--submit")
	must(t, oko(t, "eval", "first.value+' '+submits.join(',')"), "old 0,0")
	oko(t, "eval", `()=>{field.onfocus=null;field.focus();field.oninput=()=>first.focus()}`)
	r := actionJSON(t, true, "type", "x", "--submit")
	if r["dispatch"] != "unsent" {
		t.Fatal(r)
	}
	must(t, oko(t, "eval", "submits.join(',')"), "0,0")
}

func TestReliableHoverReorder(t *testing.T) {
	oko(t, "open", base+"/reliable.html")
	oko(t, "eval", `()=>{target.disabled=false; target.onmouseenter=()=>row.prepend(other)}`)
	oko(t, "hover", "#first")
	oko(t, "click", "#target")
	if got := strings.TrimSpace(oko(t, "eval", "hits.join(',')")); got != "target" {
		t.Fatal(got)
	}
}

func TestReliableLimitBoundary(t *testing.T) {
	oko(t, "open", base+"/signals.html")
	for _, n := range []string{"4999", "5000", "5001"} {
		oko(t, "eval", "()=>{document.body.innerHTML='<button>Item</button>'.repeat("+n+")}")
		r := actionJSON(t, false, "snap", "--max", "1")
		if (r["incomplete"] == true) != (n == "5001") {
			t.Fatalf("n=%s: %v", n, r["incomplete"])
		}
	}
}

func TestReliableKeyboardTimeout(t *testing.T) {
	srv, subs := startClickTraceServer(t)
	oko(t, "open", srv+"/reliable.html")
	oko(t, "eval", `()=>{document.forms[1].onsubmit=e=>{e.preventDefault();fetch('/api/submit-slow',{method:'POST'})};field.focus()}`)
	msg := oko(t, "!", "type", "x", "--submit", "--trace", "--wait-text", "Success", "--timeout", "800ms")
	must(t, msg, "dispatch: sent", "wait: timeout", "pending")
	if subs.Load() != 1 {
		t.Fatal(subs.Load())
	}
}

func TestReliableInitialFocus(t *testing.T) {
	// The first input event on an unfocused window can trigger deferred focus handlers.
	const name = "fresh-editor"
	as(t, name, "open", base+"/reliable.html", "--new")
	defer as(t, name, "close")
	as(t, name, "eval", `()=>{first.focus();field.onfocus=()=>first.focus()}`)
	as(t, name, "!", "type", "xyz", "--into", "#field", "--submit")
	if got := strings.TrimSpace(as(t, name, "eval", "first.value+' '+field.value+' '+submits.join(',')")); got != "old  0,0" {
		t.Fatal(got)
	}
}

func TestReliableRejectedSubmission(t *testing.T) {
	oko(t, "open", base+"/reliable.html")
	oko(t, "eval", `()=>{field.onbeforeinput=e=>e.preventDefault()}`)
	r := actionJSON(t, true, "type", "abc", "--into", "#field", "--submit", "--trace")
	if r["dispatch"] != "unsent" {
		t.Fatal(r)
	}
	must(t, oko(t, "eval", "submits.join(',')"), "0,0")
}

func TestReliableWaitConditions(t *testing.T) {
	oko(t, "open", base+"/reliable.html")
	oko(t, "wait", "#field", "--gone", "#missing", "--url", "/reliable.html", "--text", "Already saved")
	oko(t, "!", "wait", "--gone", "#field", "--timeout", "350ms")
	oko(t, "eval", `()=>{field.hidden=true}`)
	oko(t, "wait", "--gone", "#field")
	r := actionJSON(t, true, "click", "#other", "--wait-gone", "[")
	if r["dispatch"] != "unsent" {
		t.Fatal(r)
	}
	must(t, oko(t, "eval", "hits.length"), "0")
}

func TestReliableSubmitInFrame(t *testing.T) {
	oko(t, "open", base+"/reliable.html")
	oko(t, "eval", `()=>new Promise(ok=>{
  const f=document.createElement('iframe');
  f.srcdoc='<form onsubmit="event.preventDefault();parent.framed=input.value"><input id=input></form>';
  f.onload=()=>{f.contentDocument.getElementById('input').focus();ok()};
  document.body.append(f);
})`)
	oko(t, "type", "abc", "--submit")
	must(t, oko(t, "eval", "window.framed"), "abc")
}

func TestReliableBatchFillError(t *testing.T) {
	oko(t, "open", base+"/reliable.html")
	oko(t, "eval", `()=>{const s=document.createElement('select');s.id='pick';s.innerHTML='<option>a</option>';document.body.append(s)}`)
	r := actionJSON(t, true, "batch", workflowFile(t, `[{"action":"fill","target":"#pick","value":"hidden-value"}]`))
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), "hidden-value") || !strings.Contains(string(b), "no option") {
		t.Fatal(string(b))
	}
}
