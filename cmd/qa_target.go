package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-rod/rod"
	"github.com/spf13/cobra"
)

// Resolve ephemeral exploration refs while their document is still alive.
// Store an alternative for review. A changed selector never authorizes input.
const qaLocatorJS = `function(){
 if(this.ownerDocument!==document||this.getRootNode()!==document)return '';
 for(const attr of ['data-testid','id','name','aria-label']){
  const value=this.getAttribute(attr);
  if(!value||value.length>120)continue;
  const css=this.localName+'['+attr+'="'+CSS.escape(value)+'"]';
  if(document.querySelectorAll(css).length===1)return css;
 }
 return '';
}`

func (c *qaCapture) prepare(p *rod.Page) error {
	st := c.spec
	target := st.Target
	switch st.Action {
	case "assert":
		if len(st.Args) < 2 {
			return nil
		}
		switch st.Args[0] {
		case "checked", "unchecked", "value", "visible", "hidden", "enabled", "disabled":
			target = st.Args[1]
		default:
			return nil
		}
	case "click", "fill", "type", "hover", "wait":
	default:
		return nil
	}
	if target == "" {
		return nil
	}
	if !refRe.MatchString(target) && !strings.HasPrefix(target, "text=") {
		n, err := p.Eval(`s=>document.querySelectorAll(s).length`, target)
		if err != nil {
			return errors.New("invalid CSS selector")
		}
		if n.Value.Int() > 1 && (st.Action == "click" || st.Action == "fill" || st.Action == "type") {
			return errors.New("ambiguous target")
		}
	}
	el, err := element(p, target)
	if err != nil {
		if st.Label != "" {
			res, e := p.Eval(`label=>{
     const items=[...document.querySelectorAll('button,input,textarea,select,a,[role=button]')].filter(el=>
      (el.getAttribute('aria-label')||el.labels?.[0]?.innerText||el.innerText||'').trim()===label&&el.getClientRects().length);
     return items.length===1 ? (`+qaLocatorJS+`).call(items[0]) : '';
   }`, st.Label)
			if e == nil {
				c.e.Suggestion = res.Value.Str()
			}
		}
		if st.Action == "assert" || st.Action == "wait" {
			return nil
		}
		return err
	}
	if refRe.MatchString(target) {
		if res, e := el.Eval(qaLocatorJS); e == nil {
			c.e.Locator = res.Value.Str()
		}
	}
	if st.Action != "click" {
		return nil
	}
	res, err := el.Eval(`function(){return {
    name:[this.innerText,this.title,this.getAttribute('aria-label'),this.getAttribute('value')].join(' '),
    href:this.closest('a')?.href||'',
    label:(this.getAttribute('aria-label')||this.innerText||'').trim().slice(0,100)
 }}`)
	if err != nil {
		return err
	}
	v := res.Value
	if href := v.Get("href").Str(); href != "" {
		if _, err = c.q.resolve(href); err != nil {
			return err
		}
	}
	if !c.allow && qaRisk.MatchString(v.Get("name").Str()) {
		return errors.New("potentially destructive control needs --allow-destructive")
	}
	if st.Label != "" && st.Label != v.Get("label").Str() {
		return errors.New("target label changed")
	}
	return nil
}

func (q *qaProject) baseline(id string) error {
	if !qaID.MatchString(id) {
		return errors.New("invalid baseline ID")
	}
	if err := os.MkdirAll(filepath.Join(q.root, "baselines"), 0700); err != nil {
		return err
	}
	path := filepath.Join(q.root, "baselines", id+".png")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		return errors.New("baseline already exists, use a new reviewed ID")
	}
	st := qaSpec{Action: "baseline", Name: "Capture visual baseline", Target: id}
	return q.recordStep(st, st, "test", false, func() error {
		return run(func(s *session) error {
			p, err := s.page()
			if err != nil {
				return err
			}
			data, err := q.png(p)
			if err != nil {
				return err
			}
			if err = writeActions(path, data); err != nil {
				return err
			}
			return printJSON(map[string]string{"baseline": path})
		})
	})
}
func (q *qaProject) discover() error {
	st := qaSpec{Action: "discover", Name: "Inventory the current view"}
	return q.recordStep(st, st, "test", false, func() error {
		return run(func(s *session) error {
			p, err := s.page()
			if err != nil {
				return err
			}
			raw, err := evalJSON(p, `()=>{
    const available=el=>el.getClientRects().length&&!el.closest('[data-private],[data-qa-mask],[aria-hidden=true]');
    const labels=s=>[...document.querySelectorAll(s)].filter(available).map(el=>
      (el.getAttribute('aria-label')||el.innerText||'').trim().slice(0,100)).filter(Boolean).slice(0,100);
    return {path:location.pathname,headings:labels('h1,h2,h3'),actions:labels('button,[role=button],[role=tab]'),
       links:[...new Set([...document.links].filter(el=>available(el)&&el.origin===location.origin).map(el=>el.pathname))].slice(0,100),
       forms:[...document.forms].map(f=>({method:f.method,controls:[...f.elements].filter(available).map(el=>el.type)})).slice(0,40)};
   }`)
			if err != nil {
				return err
			}
			var view map[string]any
			if err = json.Unmarshal(raw, &view); err != nil {
				return err
			}
			file := qaActive.store("view.json", raw)
			if file == "" {
				return fmt.Errorf("could not save view inventory")
			}
			qaActive.e.Note = "Inventory in " + file
			return printJSON(view)
		})
	})
}
func qaTargetCommands() {
	qaCmd.AddCommand(
		qaCommand("baseline ID", "Save a named masked screenshot for visual assertions", cobra.ExactArgs(1), true, func(q *qaProject, args []string) error { return q.baseline(args[0]) }),
		qaCommand("discover", "Record current routes, headings, actions and form structure", cobra.NoArgs, true, func(q *qaProject, _ []string) error { return q.discover() }),
	)
}
