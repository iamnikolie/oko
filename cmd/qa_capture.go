package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/png"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/spf13/cobra"
)

type qaCapture struct {
	q     *qaProject
	e     qaEvent
	spec  qaSpec
	allow bool
}

var qaActive *qaCapture
var qaAllow bool

func qaSafeURL(raw string) string {
	u, err := actionURL(raw)
	if err != nil {
		return ""
	}
	return u.String()
}
func (c *qaCapture) path(suffix string) string {
	return fmt.Sprintf("evidence/%04d-%s", c.e.Number, suffix)
}
func (c *qaCapture) store(suffix string, data []byte) string {
	if len(data) == 0 {
		return ""
	}
	name := c.path(suffix)
	if err := writeActions(filepath.Join(c.q.dir(), name), data); err != nil {
		c.e.Note += " evidence write failed"
		return ""
	}
	if c.e.Digests == nil {
		c.e.Digests = map[string]string{}
	}
	c.e.Digests[name] = fingerprint(string(data))
	return name
}

// Mask form fields, private regions and embedded documents in memory.
// Raw viewport pixels are never written to the project.
func (q *qaProject) png(p *rod.Page) ([]byte, error) {
	type masks struct {
		W, H float64
		R    [][4]float64
	}
	var m masks
	read := func() error {
		raw, err := evalJSON(p, `(origin,extra)=>{
    if(location.origin!==new URL(origin).origin && location.href!=='about:blank')return null;
    const selectors=['input','textarea','select','[contenteditable]','[data-private]','[data-qa-mask]','iframe','video','canvas',...(extra||[])];
    const rects=[];
    function scan(root){
      for(const e of root.querySelectorAll(selectors.join(','))){
        const r=e.getBoundingClientRect();
        if(r.width&&r.height)rects.push([r.left,r.top,r.right,r.bottom]);
      }
      for(const e of root.querySelectorAll('*'))if(e.shadowRoot)scan(e.shadowRoot);
    }
    scan(document);return {w:innerWidth,h:innerHeight,r:rects};
  }`, q.r.Base, q.r.Mask)
		if err != nil {
			return err
		}
		var next masks
		if err = json.Unmarshal(raw, &next); err != nil || next.W <= 0 || next.H <= 0 {
			return errors.New("cannot establish screenshot masks")
		}
		if m.W != 0 && (m.W != next.W || m.H != next.H) {
			return errors.New("viewport changed")
		}
		m.W, m.H = next.W, next.H
		m.R = append(m.R, next.R...)
		return nil
	}
	if err := read(); err != nil {
		return nil, err
	}
	data, err := p.Screenshot(false, &proto.PageCaptureScreenshot{Format: proto.PageCaptureScreenshotFormatPng})
	if err != nil {
		return nil, err
	}
	if err = read(); err != nil {
		return nil, err
	}
	if len(m.R) == 0 {
		return data, nil
	}
	im, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	out := toNRGBA(im)
	sx, sy := float64(out.Bounds().Dx())/m.W, float64(out.Bounds().Dy())/m.H
	for _, r := range m.R {
		box := image.Rect(int(math.Floor(r[0]*sx))-2, int(math.Floor(r[1]*sy))-2, int(math.Ceil(r[2]*sx))+2, int(math.Ceil(r[3]*sy))+2)
		draw.Draw(out, box, image.NewUniform(color.NRGBA{42, 49, 62, 255}), image.Point{}, draw.Src)
	}
	var buf bytes.Buffer
	err = png.Encode(&buf, out)
	return buf.Bytes(), err
}

func qaGIF(frames [][]byte) []byte {
	// A fixed 3:3:2 palette avoids a 256-entry nearest-colour search at
	// every pixel. Keep full resolution for the paired PNG files.
	var g gif.GIF
	colors := make(color.Palette, 256)
	for i := range colors {
		colors[i] = color.RGBA{R: uint8((i >> 5) * 255 / 7), G: uint8((i >> 2 & 7) * 255 / 7), B: uint8((i & 3) * 85), A: 255}
	}
	for _, data := range frames {
		im, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			continue
		}
		src := toNRGBA(im)
		width, height := src.Bounds().Dx(), src.Bounds().Dy()
		w := min(width, 800)
		h := max(1, height*w/width)
		bounds := image.Rect(0, 0, w, h)
		if len(g.Image) > 0 && bounds != g.Image[0].Bounds() {
			continue
		}
		dst := image.NewPaletted(bounds, colors)
		for y := 0; y < h; y++ {
			row := src.Pix[(y*height/h)*src.Stride:]
			for x := 0; x < w; x++ {
				i := x * width / w * 4
				dst.Pix[y*dst.Stride+x] = row[i]&0xe0 | (row[i+1]>>3)&0x1c | row[i+2]>>6
			}
		}
		g.Image = append(g.Image, dst)
		g.Delay = append(g.Delay, 25)
	}
	if len(g.Image) < 2 {
		return nil
	}
	g.Delay[len(g.Delay)-1] = 80
	var buf bytes.Buffer
	if gif.EncodeAll(&buf, &g) != nil {
		return nil
	}
	return buf.Bytes()
}

// Store structural changes only. Input values and page text stay in memory.
func qaDOM(p *rod.Page) map[string]string {
	b, err := evalJSON(p, `()=>Object.fromEntries([...document.querySelectorAll('a,button,input,textarea,select,h1,h2,h3,[role],[aria-live]')].slice(0,1000).map((el,i)=>
 [el.localName+'['+i+']',[el.innerText?.slice(0,240),el.checked,el.disabled,el.getAttribute('aria-expanded'),el.getClientRects().length>0].join('|')]))`)
	var rows map[string]string
	if err == nil {
		_ = json.Unmarshal(b, &rows)
	}
	return rows
}

func (c *qaCapture) observe(s *session, fn func(*session) error) error {
	if s.prof.State.Extension {
		return errExtUnsupported("qa")
	}
	s.strict = true
	p, err := s.page()
	if err != nil {
		return err
	}
	s.qaPage = p
	defer func() { s.qaPage = nil }()
	info, err := p.Info()
	if err != nil {
		return err
	}
	if info.URL == "about:blank" && c.spec.Action != "open" {
		return errors.New("open a test page for this role first")
	}
	if info.URL != "about:blank" && originOf(info.URL) != originOf(c.q.r.Base) {
		return errors.New("outside QA origin")
	}
	if err = c.q.observeRole(s, p); err != nil {
		return err
	}
	before := qaDOM(p)
	var first, last []byte
	if c.q.r.Screens || c.q.r.Video {
		first, err = c.q.png(p)
		if err != nil {
			return fmt.Errorf("before screenshot unavailable: %w", err)
		}
		c.e.Before = c.store("before.png", first)
	}
	if err := c.prepare(p); err != nil {
		c.e.URL = qaSafeURL(info.URL)
		c.e.After = c.e.Before
		return err
	}
	tracer, err := startClickTracer(s, p)
	if err != nil {
		return err
	}
	done := make(chan struct{})
	frames := make(chan [][]byte, 1)
	if c.q.r.Video {
		go func() {
			ticker := time.NewTicker(220 * time.Millisecond)
			defer ticker.Stop()
			captured := [][]byte{first}
			for len(captured) < 24 {
				select {
				case <-done:
					frames <- captured
					return
				case <-ticker.C:
					if img, e := c.q.png(p.Timeout(time.Second)); e == nil {
						captured = append(captured, img)
					}
				}
			}
			frames <- captured
		}()
	}
	tracer.arm()
	opErr := fn(s)
	close(done)
	trace := tracer.stop()
	if c.e.WindowStart == 0 {
		for _, req := range trace.Requests {
			req.URL = qaSafeURL(req.URL)
			req.Error = ""
			if req.URL != "" {
				c.e.Requests = append(c.e.Requests, req)
			}
		}
		for _, line := range trace.ConsoleErrors {
			c.e.Errors = append(c.e.Errors, line.Level+" "+fingerprint(line.Text)[:10])
		}
	}
	if info, e := p.Info(); e == nil {
		c.e.URL = qaSafeURL(info.URL)
		if originOf(info.URL) != originOf(c.q.r.Base) && info.URL != "about:blank" {
			return errors.New("page left QA origin")
		}
	} else if opErr == nil {
		opErr = e
	}
	after := qaDOM(p)
	if before != nil && after != nil {
		for k, v := range after {
			if old, ok := before[k]; !ok {
				c.e.Changes = append(c.e.Changes, "+ "+k)
			} else if old != v {
				c.e.Changes = append(c.e.Changes, "~ "+k)
			}
		}
		for k := range before {
			if _, ok := after[k]; !ok {
				c.e.Changes = append(c.e.Changes, "- "+k)
			}
		}
	}
	sort.Strings(c.e.Changes)
	if c.q.r.Screens || c.q.r.Video {
		last, err = c.q.png(p)
		if err != nil {
			c.e.Note += " after screenshot unavailable"
		} else {
			c.e.After = c.store("after.png", last)
		}
	}
	if c.q.r.Video {
		c.e.Clip = c.store("clip.gif", qaGIF(append(<-frames, last)))
	}
	if c.q.r.Strict && opErr == nil && ((c.q.r.Screens || c.q.r.Video) && (c.e.Before == "" || c.e.After == "") || c.q.r.Video && c.e.Clip == "") {
		return errors.New("incomplete evidence")
	}
	if c.e.Note != "" && strings.Contains(c.e.Note, "evidence write failed") && opErr == nil {
		return errors.New("evidence write failed")
	}
	return opErr
}

func (q *qaProject) recordStep(src, live qaSpec, phase string, allow bool, fn func() error) error {
	current := q.current()
	if current == nil {
		return errors.New("start a QA case first")
	}
	if live.Role != "" {
		if err := q.role(live.Role); err != nil {
			return err
		}
	}
	src.Role = q.r.Role
	if src.Name == "" {
		src.Name = q.r.Label
	}
	if src.Name == "" {
		src.Name = src.Action
	}
	n := len(q.r.Events) + 1
	if src.Action == "fill" || src.Action == "type" {
		if !qaParam.MatchString(src.Value) {
			src.Value = fmt.Sprintf("{{input_%d}}", n)
		}
	}
	if src.Action == "open" && !qaParam.MatchString(src.Target) {
		if u, e := url.Parse(src.Target); e == nil {
			src.Target = u.EscapedPath()
			if src.Target == "" {
				src.Target = "/"
			}
		}
	}
	if src.Action == "assert" && len(src.Args) == 3 && (src.Args[0] == "value" || src.Args[0] == "blur-value") && !qaParam.MatchString(src.Args[2]) {
		src.Args = append([]string(nil), src.Args...)
		src.Args[2] = fmt.Sprintf("{{expected_%d}}", n)
	}
	cap := &qaCapture{q: q, spec: live, allow: allow, e: qaEvent{Number: n, Case: current.ID, Step: src, Phase: phase, Started: time.Now().UTC(), Status: qaPending}}
	if src.Action == "assert" {
		cap.e.Expected = strings.Join(src.Args, " ")
	} else if src.isCheck() {
		exp, _ := resolveClickExpectation(src.WaitText, src.WaitGone, src.WaitURL)
		cap.e.Expected = exp.kind + " " + exp.value
	}
	old, oldProfile, oldTab := qaActive, profileName, tabFlag
	qaActive = cap
	profileName = q.profile(q.r.Role)
	tabFlag = ""
	defer func() { qaActive = old; profileName = oldProfile; tabFlag = oldTab }()
	// Preserve a pending event across interruption. Never repeat an uncertain input.
	q.r.Events = append(q.r.Events, cap.e)
	if err := q.pending(cap.e); err != nil {
		return err
	}
	var err error
	if !allow && (live.Destructive || qaRisk.MatchString(live.Target+" "+live.Name) && live.Action == "click") {
		err = errors.New("destructive step requires --allow-destructive")
		cap.e.Actual = "blocked by destructive step policy"
	} else {
		err = fn()
	}
	cap.e.MS = time.Since(cap.e.Started).Milliseconds()
	cap.e.Status = qaPass
	if err != nil {
		cap.e.Status = qaFail
		if cap.e.Actual == "" {
			cap.e.Actual = qaError(err)
		}
	}
	if cap.e.Actual == "" {
		cap.e.Actual = "completed"
	}
	q.r.Events[n-1] = cap.e
	if e := q.complete(cap.e); e != nil {
		q.r.Events[n-1].Status = qaPending
		return e
	}
	return err
}
func qaError(err error) string {
	for _, hint := range []string{"deadline exceeded", "timed out", "no element matches", "no visible element", "target moved", "focus changed", "field did not retain", "invalid CSS selector", "destructive", "outside QA origin", "left QA origin", "outside the configured", "assertion failed", "navigation failed", "ambiguous target", "no click observed", "missing visual baseline", "requires a successful traced action", "open a test page", "target label changed"} {
		if strings.Contains(err.Error(), hint) {
			return hint
		}
	}
	return "command failed"
}

func qaPreRun(cmd *cobra.Command, args []string) error {
	if cmd == qaCmd || cmd.Parent() == qaCmd || cmd.HasParent() && cmd.Parent().Parent() == qaCmd {
		return nil
	}
	if cmd.Parent() == nil || strings.HasPrefix(cmd.Name(), "_") {
		return checkExtSupport(cmd)
	}
	switch cmd.Name() {
	case "help", "skill", "completion", "hook":
		return checkExtSupport(cmd)
	}
	q := qaNewProject()
	if _, err := os.Stat(q.active); os.IsNotExist(err) {
		return checkExtSupport(cmd)
	}
	unlock, err := q.lock()
	if err != nil {
		return err
	}
	if err = q.resume(); err != nil {
		unlock()
		if errors.Is(err, errQAStale) {
			fmt.Fprintln(stderr, "oko:", err)
			return checkExtSupport(cmd)
		}
		return err
	}
	if q.r.Automated {
		unlock()
		return errors.New("interrupted automated run, use qa run status or qa run finish")
	}
	spec := qaSpec{Action: cmd.Name(), WaitText: clickWaitText, WaitGone: clickWaitGone, WaitURL: clickWaitURL}
	if len(args) > 0 {
		spec.Target = args[0]
	}
	switch spec.Action {
	case "open":
		if openNew {
			unlock()
			return errors.New("QA uses one tab per role")
		}
		args[0], err = q.resolve(args[0])
		spec.Target = args[0]
	case "assert":
		spec.Target = ""
		spec.Args = args
	case "click":
		if clickJS || clickRight || clickDouble || clickAt_ != "" {
			err = errors.New("QA capture supports a single primary click")
		}
	case "fill":
		spec.Value = args[1]
	case "type":
		spec.Target = typeInto
		spec.Value = args[0]
		if typeSubmit {
			spec.Args = []string{"submit"}
		}
	case "press":
		spec.Target = ""
		spec.Args = args
	case "wait":
		spec.Args = []string{waitText, waitURL, waitGone}
	case "read", "text", "snap", "check", "hover", "reload", "console", "net", "perf", "scroll":
	case "shot":
		if len(args) > 0 || shotFull || shotOut != "" || shotDiff != "" || shotWidths != "" {
			err = errors.New("use plain shot for masked QA evidence")
		}
	default:
		err = fmt.Errorf("%s is outside QA capture, finish the active run first", spec.Action)
	}
	if tabFlag != "" || forceFlag {
		err = errors.New("QA commands use their own test tab")
	}
	if err != nil {
		unlock()
		return err
	}
	original := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		defer unlock()
		return q.recordStep(spec, spec, "test", qaAllow, func() error {
			if spec.Action == "shot" {
				return run(func(s *session) error {
					path := filepath.Join(q.dir(), qaActive.e.Before)
					if !q.r.Screens && !q.r.Video {
						return errors.New("screenshots disabled")
					}
					if jsonOutput {
						return printJSON(map[string]string{"path": path})
					}
					fmt.Fprintln(stdout, path)
					return nil
				})
			}
			return original(cmd, args)
		})
	}
	return nil
}
