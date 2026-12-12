package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/cdp"
	"github.com/go-rod/rod/lib/proto"
)

// Cross-origin iframes (payment widgets, embedded forms, captchas) are not
// reachable from the page's JavaScript, so the in-page snapshot cannot see
// them. oko lists them from the top page, attaches to each frame through CDP
// and snapshots it separately; their refs carry the frame number: f1e3.

// Keep frame numbers stable across removal, hiding and DOM reordering.
// Rebuilding the current lookup drops detached frame elements.
const framesJS = `function (viewport,modal) {
 const out=[],list=[];
 const ids=window.__okoFrameIds ||= new WeakMap();
 window.__okoFrameSeq ||= 0;
 for(const f of document.querySelectorAll('iframe,frame')){
   if(f.contentDocument) continue;
   const r=f.getBoundingClientRect(), st=getComputedStyle(f);
   if(r.width<40||r.height<40||st.visibility==='hidden'||st.display==='none')continue;
   const x=r.left+f.clientLeft,y=r.top+f.clientTop;
   const clip=[Math.max(0,-x),Math.max(0,-y),Math.min(f.clientWidth,innerWidth-x),Math.min(f.clientHeight,innerHeight-y)];

   if(!ids.has(f)) ids.set(f,++window.__okoFrameSeq);
   const n=ids.get(f);
   list[n-1]=f;
   if(modal && !window.__okoModal?.contains(f))continue;
   if(viewport && (clip[2]<=clip[0]||clip[3]<=clip[1]))continue;
   let origin='';
   try { origin=new URL(f.src,location.href).origin } catch {}
   out.push({n,clip,title:f.title||f.name||'',origin});
 }
 window.__okoFrames=list;
 return out
}`

type frameInfo struct {
	N      int        `json:"n"`
	Title  string     `json:"title"`
	Origin string     `json:"origin"`
	Clip   [4]float64 `json:"clip"`
}

func crossFrames(p *rod.Page, viewport, modal bool) ([]frameInfo, error) {
	raw, err := evalJSON(p, framesJS, viewport, modal)
	if err != nil {
		return nil, err
	}
	var fs []frameInfo
	err = json.Unmarshal(raw, &fs)
	return fs, err
}

// framePage attaches to frame n (1-based, as registered by the last
// snapshot or read of the top page) and returns it with its offset in the
// top page's viewport.
func framePage(p *rod.Page, n int) (*rod.Page, *rod.Element, error) {
	pn := p.Sleeper(rod.NotFoundSleeper)
	el, err := pn.ElementByJS(rod.Eval(`(i) => {const f=window.__okoFrames?.[i];return f?.isConnected ? f : null}`, n-1))
	if isNotFound(err) {
		return nil, nil, goneErrorf("frame f%d is not on the page any more; run 'oko snap' again", n)
	}
	if err != nil {
		return nil, nil, err
	}
	node, err := el.Describe(1, false)
	if err != nil {
		return nil, nil, err
	}
	var fp *rod.Page
	if node.ContentDocument != nil {
		// Same renderer process (cross-origin but same site): rod can
		// address the frame's document directly.
		fp, err = el.Frame()
	} else {
		// Out-of-process frame (a different site): it is its own target,
		// whose id is the frame id; attach to it.
		fp, err = p.Browser().PageFromTarget(proto.TargetTargetID(node.FrameID))
	}
	if err != nil {
		return nil, nil, fmt.Errorf("attach to frame f%d: %w", n, err)
	}
	return fp, el, nil
}

// The outer frame is needed for focus verification and absolute mouse
// coordinates. Read its current position after scrolling or layout changes.
var targetFrames = map[*rod.Element]*rod.Element{}

func frameOffset(el *rod.Element) ([2]float64, error) {
	frame := targetFrames[el]
	if frame == nil {
		return [2]float64{}, nil
	}
	res, err := frame.Eval(`function(){
  const r=this.getBoundingClientRect()
  return [r.left+this.clientLeft,r.top+this.clientTop]
 }`)
	if err != nil {
		return [2]float64{}, err
	}
	a := res.Value.Arr()
	return [2]float64{a[0].Num(), a[1].Num()}, nil
}

type frameSnapshot struct {
	ID     string      `json:"id"`
	Title  string      `json:"title"`
	Origin string      `json:"origin"`
	Why    string      `json:"unavailable,omitempty"`
	Page   *snapResult `json:"page,omitempty"`
}

func frameSnapshots(p *rod.Page, o snapOpts, modal bool) ([]frameSnapshot, error) {
	fs, err := crossFrames(p, o.viewport, modal)
	if err != nil {
		return nil, err
	}
	out := make([]frameSnapshot, 0, len(fs))
	for _, f := range fs {
		fr := frameSnapshot{ID: fmt.Sprintf("f%d", f.N), Title: f.Title, Origin: f.Origin}
		fp, _, err := framePage(p, f.N)
		if err == nil {
			fo := o
			fo.prefix = fr.ID
			fo.key = string(p.TargetID) + "#" + fr.ID
			fo.clip = &f.Clip
			fr.Page, err = takeSnapshot(fp, fo, false)
		}
		if err != nil {
			var ce *cdp.Error
			fr.Why = "could not read this frame"
			if errors.As(err, &ce) && strings.Contains(ce.Message, "bound to it") {
				fr.Why = "not driven: " + ce.Message
			}
		}
		out = append(out, fr)
		if fr.Page != nil {
			o.offset -= fr.Page.Skipped
			if fr.Page.Incomplete {
				break
			}
		}
	}
	return out, nil
}
