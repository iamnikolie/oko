package cmd

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

var decimalUS = regexp.MustCompile(`^[+-]?(?:[0-9]+|[0-9]{1,3}(?:,[0-9]{3})+)(?:\.[0-9]+)?$`)

// Compare scaled integers, including exact half cents. Never round a float.
func qaAmount(s, locale, precision, mode string) (*big.Int, error) {
	s = strings.TrimSpace(s)
	if locale == "de-DE" {
		s = strings.NewReplacer(".", ",", ",", ".").Replace(s)
	} else if locale != "en-US" {
		return nil, errors.New("use en-US or de-DE")
	}
	n, err := strconv.Atoi(precision)
	if err != nil || n < 0 || n > 12 || len(s) > 128 || !decimalUS.MatchString(s) || (mode != "half-even" && mode != "half-up") {
		return nil, errors.New("invalid decimal, precision (0..12) or rounding (half-even, half-up)")
	}
	x, ok := new(big.Rat).SetString(strings.ReplaceAll(s, ",", ""))
	if !ok {
		return nil, errors.New("invalid decimal")
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
	num := new(big.Int).Mul(x.Num(), scale)
	v, r := new(big.Int), new(big.Int)
	v.QuoRem(num, x.Denom(), r)
	cmp := r.Lsh(r.Abs(r), 1).Cmp(x.Denom())
	if cmp > 0 || cmp == 0 && (mode == "half-up" || v.Bit(0) == 1) {
		v.Add(v, big.NewInt(int64(x.Sign())))
	}
	return v, nil
}

const qaReadValueJS = `(s,kind,args)=>{
 const visible=e=>e&&e.getClientRects().length&&getComputedStyle(e).visibility==='visible'&&getComputedStyle(e).opacity!=='0';
 const matches=Array.from(document.querySelectorAll(s)).filter(visible);
 if(matches.length!==1)return {error:matches.length?'ambiguous target':'absent'};
 const el=matches[0];
 const text=e=>e.innerText.trim();
 if(kind==='focus-within')return {value:String(el.contains(document.activeElement))};
 if(kind==='ready'){
 const r=el.getBoundingClientRect(),at=document.elementFromPoint(r.x+r.width/2,r.y+r.height/2);
 if(!at||!el.contains(at)||el.matches(':disabled')||el.closest('[inert],[aria-disabled=true],[aria-busy=true]'))return {error:'not ready'};
 return {value:JSON.stringify([r.x,r.y,r.width,r.height])};
 }
 if(kind==='cell'){
 const rows=[...el.querySelectorAll('tr,[role=row]')].filter(visible);
 const headers=[...el.querySelectorAll('thead th,[role=columnheader]')].filter(visible).map(text);
 const [key,id,col]=args;
 if([key,col].some(x=>headers.filter(v=>v===x).length!==1))return {error:'missing or ambiguous column'};
 const cells=rows.map(r=>[...r.querySelectorAll(':scope > td,:scope > [role=cell],:scope > [role=gridcell]')].filter(visible))
 .filter(c=>c.length===headers.length&&text(c[headers.indexOf(key)])===id);
 if(cells.length!==1)return {error:cells.length?'ambiguous row':'row not rendered'};
 return {value:text(cells[0][headers.indexOf(col)])};
 }
 if(kind==='blur-value'&&el===document.activeElement)return {error:'still focused'};
 if(kind==='exact-text'||kind==='text')return {value:text(el)};
 if((kind==='value'||kind==='blur-value')&&!('value' in el))return {error:'expected form control'};
 if(el.type==='password')return {error:'private field'};
 if(kind==='checked')return el.matches('input[type=checkbox],input[type=radio]')?{value:String(el.checked)}:{error:'unsupported control'};
 return {value:'value' in el?String(el.value):text(el)};
}`

func qaReadValue(p *rod.Page, selector, kind string, args []string) (string, string, error) {
	r, err := p.Eval(qaReadValueJS, selector, kind, args)
	if err != nil {
		return "", "", err
	}
	if r.Value.Has("error") {
		return "", r.Value.Get("error").Str(), nil
	}
	return r.Value.Get("value").Str(), "", nil
}
func qaValueCheck(p *rod.Page, a []string) (bool, string, error) {
	value, issue, err := qaReadValue(p, a[1], a[0], a[2:])
	if err != nil || issue != "" {
		return false, issue, err
	}
	switch a[0] {
	case "ready":
		select {
		case <-p.GetContext().Done():
			return false, "unstable", p.GetContext().Err()
		case <-time.After(100 * time.Millisecond):
		}
		v, msg, err := qaReadValue(p, a[1], a[0], nil)
		ok := v == value && msg == ""
		return ok, fmt.Sprintf("stable and unobstructed=%t", ok), err
	case "focus-within":
		return value == "true", "focus within=" + value, nil
	case "money":
		want, err := qaAmount(a[2], a[3], a[4], a[5])
		if err != nil {
			return false, "invalid expectation", err
		}
		got, err := qaAmount(value, a[3], a[4], a[5])
		if err != nil {
			return false, "invalid displayed amount", nil
		}
		match := want.Cmp(got) == 0
		return match, fmt.Sprintf("rounded amount matches=%t", match), nil
	}
	ok := value == a[len(a)-1]
	return ok, fmt.Sprintf("exact match=%t", ok), nil
}

func (q *qaProject) captureValue(p *rod.Page, st qaSpec) error {
	v, issue, err := qaReadValue(p, st.Target, st.Args[1], nil)
	if err != nil {
		return err
	}
	if issue != "" || len(v) > 4096 || v == "" {
		return errors.New("capture missing or ambiguous")
	}
	if st.Args[1] == "decimal" && !decimalUS.MatchString(v) {
		return errors.New("invalid captured decimal")
	}
	q.outputs[st.Args[0]] = v
	return nil
}

// Outputs are case-local and may only flow into data positions.
func (q *qaProject) bindOutputs(st *qaSpec) error {
	var err error
	if st.Action == "fill" || st.Action == "type" {
		st.Value, err = qaExpand(st.Value, q.outputs)
	}
	if st.Action == "assert" && len(st.Args) > 2 {
		for i := 2; i < len(st.Args); i++ {
			if strings.Contains(st.Args[i], "{{") {
				st.Args[i], err = qaExpand(st.Args[i], q.outputs)
				if err != nil {
					return err
				}
			}
		}
	}
	return err
}
func qaViewport(raw string) (int, int, error) {
	m := sizeRe.FindStringSubmatch(raw)
	if m == nil {
		return 0, 0, errors.New("use WIDTHxHEIGHT")
	}
	w, _ := strconv.Atoi(m[1])
	h, _ := strconv.Atoi(m[2])
	if w < 240 || h < 240 || w > 4096 || h > 4096 {
		return 0, 0, errors.New("viewport outside 240..4096")
	}
	return w, h, nil
}
func (q *qaProject) emulate(p *rod.Page, st qaSpec) error {
	obs := q.observers[q.r.Role]
	if obs == nil {
		return errors.New("emulation needs a continuous observer")
	}
	holder := obs.trace.p.Context(p.GetContext())
	if st.Action == "viewport" {
		w, h, err := qaViewport(st.Target)
		if err != nil {
			return err
		}
		return (proto.EmulationSetDeviceMetricsOverride{Width: w, Height: h, Mobile: w < 500, DeviceScaleFactor: 1}).Call(holder)
	}
	return (proto.NetworkEmulateNetworkConditions{Offline: st.Target == "offline", DownloadThroughput: -1, UploadThroughput: -1}).Call(holder)
}
