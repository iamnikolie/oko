package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/iamnikolie/oko/internal/chrome"
	"gopkg.in/yaml.v3"
)

const (
	qaBlocked = "BLOCKED"
	qaPass    = "PASS"
	qaFail    = "FAIL"
	qaPending = "INCOMPLETE"
	qaRunning = "RUNNING"
)

type qaConfig struct {
	Base    string   `yaml:"base_url"`
	Roles   []string `yaml:"roles"`
	Screens bool     `yaml:"screenshots"`
	Video   bool     `yaml:"video"`
	Mask    []string `yaml:"mask,omitempty"`
}
type qaSpec struct {
	Label       string   `yaml:"label,omitempty" json:"label,omitempty"`
	WaitText    string   `yaml:"wait_text,omitempty" json:"wait_text,omitempty"`
	WaitGone    string   `yaml:"wait_gone,omitempty" json:"wait_gone,omitempty"`
	WaitURL     string   `yaml:"wait_url,omitempty" json:"wait_url,omitempty"`
	Name        string   `yaml:"name,omitempty" json:"name,omitempty"`
	Action      string   `yaml:"action" json:"action"`
	Target      string   `yaml:"target,omitempty" json:"target,omitempty"`
	Value       string   `yaml:"value,omitempty" json:"value,omitempty"`
	Args        []string `yaml:"args,omitempty" json:"args,omitempty"`
	Role        string   `yaml:"role,omitempty" json:"role,omitempty"`
	Destructive bool     `yaml:"destructive,omitempty" json:"destructive,omitempty"`
}
type qaCase struct {
	Depends       []string                     `yaml:"depends_on,omitempty"`
	Examples      map[string]map[string]string `yaml:"examples,omitempty"`
	Source        string                       `yaml:"-"`
	ID            string                       `yaml:"id"`
	Title         string                       `yaml:"title"`
	Feature       string                       `yaml:"feature,omitempty"`
	Priority      string                       `yaml:"priority,omitempty"`
	Tags          []string                     `yaml:"tags,omitempty"`
	Requirements  []string                     `yaml:"requirements,omitempty"`
	Preconditions []string                     `yaml:"preconditions,omitempty"`
	Fixture       string                       `yaml:"fixture,omitempty"`
	Params        map[string]string            `yaml:"params,omitempty"`
	Draft         bool                         `yaml:"draft,omitempty"`
	Setup         []qaSpec                     `yaml:"setup,omitempty"`
	Steps         []qaSpec                     `yaml:"steps"`
	Cleanup       []qaSpec                     `yaml:"cleanup,omitempty"`
}
type qaEvent struct {
	Digests     map[string]string   `json:"digests,omitempty"`
	WindowStart int                 `json:"window_start,omitempty"`
	Locator     string              `json:"locator,omitempty"`
	Number      int                 `json:"number"`
	Case        string              `json:"case"`
	Phase       string              `json:"phase"`
	Step        qaSpec              `json:"step"`
	Started     time.Time           `json:"started"`
	MS          int64               `json:"ms"`
	Status      string              `json:"status"`
	Expected    string              `json:"expected,omitempty"`
	Actual      string              `json:"actual,omitempty"`
	Dispatch    string              `json:"dispatch,omitempty"`
	URL         string              `json:"url,omitempty"`
	Before      string              `json:"before,omitempty"`
	After       string              `json:"after,omitempty"`
	Clip        string              `json:"clip,omitempty"`
	Diff        string              `json:"diff,omitempty"`
	Changes     []string            `json:"changes,omitempty"`
	Requests    []clickTraceRequest `json:"requests,omitempty"`
	Errors      []string            `json:"console_errors,omitempty"`
	Suggestion  string              `json:"suggestion,omitempty"`
	Note        string              `json:"note,omitempty"`
}
type qaResult struct {
	First        string   `json:"first_status,omitempty"`
	Steps        int      `json:"steps,omitempty"`
	Revision     string   `json:"revision,omitempty"`
	Roles        []string `json:"roles,omitempty"`
	Depends      []string `json:"depends_on,omitempty"`
	BlockedBy    []string `json:"blocked_by,omitempty"`
	Reason       string   `json:"reason,omitempty"`
	Failure      string   `json:"failure_key,omitempty"`
	Phase        string   `json:"phase,omitempty"`
	Prior        string   `json:"previous_status,omitempty"`
	Change       string   `json:"change,omitempty"`
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Status       string   `json:"status"`
	Priority     string   `json:"priority,omitempty"`
	Feature      string   `json:"feature,omitempty"`
	Requirements []string `json:"requirements,omitempty"`
	Checks       int      `json:"checks"`
}
type qaRun struct {
	Inputs      string     `json:"input_revision,omitempty"`
	Schema      int        `json:"schema,omitempty"`
	Runner      string     `json:"runner,omitempty"`
	Environment string     `json:"environment,omitempty"`
	Parent      string     `json:"source_run,omitempty"`
	Plan        []qaResult `json:"plan,omitempty"`
	Policy      string     `json:"policy,omitempty"`
	Strict      bool       `json:"strict,omitempty"`
	Automated   bool       `json:"automated,omitempty"`
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Base        string     `json:"base_url"`
	Build       string     `json:"build,omitempty"`
	Started     time.Time  `json:"started"`
	Finished    *time.Time `json:"finished,omitempty"`
	Status      string     `json:"status"`
	Cases       []qaResult `json:"cases"`
	Events      []qaEvent  `json:"events"`
	Label       string     `json:"label,omitempty"`
	Role        string     `json:"role"`
	Roles       []string   `json:"roles"`
	Video       bool       `json:"video"`
	Screens     bool       `json:"screenshots"`
	Mask        []string   `json:"mask,omitempty"`
}
type qaProject struct {
	needsObserver bool
	preview       bool
	unresolved    map[string]bool
	outputs       map[string]string
	parent        *qaRun
	observers     map[string]*qaObserver

	root, active, home string
	cfg                qaConfig
	r                  qaRun
}

var qaID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)
var qaParam = regexp.MustCompile(`\{\{([A-Za-z][A-Za-z0-9_]*)\}\}`)
var qaRisk = regexp.MustCompile(`(?i)(delete|destroy|remove|purge|erase|checkout|purchase|publish|send invite|pay now|удал|оплат|купить)`)

func qaRoot() string {
	if root := os.Getenv("OKO_QA_DIR"); root != "" {
		abs, _ := filepath.Abs(root)
		return abs
	}
	cwd, _ := os.Getwd()
	for d := cwd; ; d = filepath.Dir(d) {
		dir := filepath.Join(d, ".qa")
		if _, err := os.Stat(filepath.Join(dir, "config.yaml")); err == nil {
			return dir
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	return filepath.Join(cwd, ".qa")
}
func qaRead(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if st, e := f.Stat(); e != nil || !st.Mode().IsRegular() || st.Size() > 2<<20 {
		return fmt.Errorf("invalid or oversized file %s", path)
	}
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err = dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return fmt.Errorf("expected a single document in %s", path)
	}
	return nil
}
func qaWriteYAML(path string, v any) error {
	b, err := yaml.Marshal(v)
	if err != nil {
		return err
	}
	return writeActions(path, b)
}
func qaBase(raw string) error {
	u, err := actionURL(raw)
	if err != nil || u.String() != raw || u.Path != "" && u.Path != "/" {
		return errors.New("base_url must be an HTTP(S) origin without path, query or credentials")
	}
	return nil
}
func qaNewProject() *qaProject {
	root := qaRoot()
	home := chrome.Home()
	key := fingerprint(root + "\x00" + sessionKey())
	return &qaProject{root: root, active: filepath.Join(home, "qa-active", key), home: home}
}
func (q *qaProject) load() error {
	if err := qaRead(filepath.Join(q.root, "config.yaml"), &q.cfg); err != nil {
		return fmt.Errorf("QA project (use oko qa init): %w", err)
	}
	if err := qaBase(q.cfg.Base); err != nil {
		return err
	}
	if len(q.cfg.Roles) == 0 {
		q.cfg.Roles = []string{"default"}
	}
	for _, r := range q.cfg.Roles {
		if !qaID.MatchString(r) {
			return errors.New("invalid role name")
		}
	}
	return nil
}
func (q *qaProject) lock() (func(), error) {
	if err := os.MkdirAll(filepath.Dir(q.active), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(q.active+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("QA session busy")
	}
	return func() { f.Close() }, nil
}
func (q *qaProject) dir() string { return filepath.Join(q.root, "runs", q.r.ID) }
func (q *qaProject) save() error {
	data, err := json.MarshalIndent(q.r, "", "  ")
	if err != nil {
		return err
	}
	return writeActions(filepath.Join(q.dir(), "run.json"), append(data, '\n'))
}
func (q *qaProject) readRun(id string) (qaRun, error) {
	var r qaRun
	if id == "" || id == "last" || id == "previous" {
		files, err := os.ReadDir(filepath.Join(q.root, "runs"))
		if err != nil {
			return r, err
		}
		var ids []string
		for _, f := range files {
			if f.IsDir() && qaID.MatchString(f.Name()) {
				ids = append(ids, f.Name())
			}
		}
		if id == "previous" && len(ids) > 0 {
			ids = ids[:len(ids)-1]
		}
		if len(ids) == 0 {
			return r, errors.New("no matching QA run")
		}
		id = ids[len(ids)-1]
	}
	if !qaID.MatchString(id) {
		return r, errors.New("invalid run ID")
	}
	data, err := os.ReadFile(filepath.Join(q.root, "runs", id, "run.json"))
	if err != nil {
		return r, err
	}
	if err = json.Unmarshal(data, &r); err != nil || r.ID != id {
		return r, errors.New("invalid QA run")
	}
	if r.Schema >= 2 && r.Automated && r.Finished == nil {
		err = qaRecover(filepath.Join(q.root, "runs", id), &r)
	}
	return r, err
}

// errQAStale reports an active-run pointer to a run that is no longer running.
var errQAStale = errors.New("stale QA run pointer")

func (q *qaProject) resume() error {
	b, err := os.ReadFile(q.active)
	if err != nil {
		return fmt.Errorf("no active QA run in this session: %w", err)
	}
	q.r, err = q.readRun(string(b))
	if errors.Is(err, fs.ErrNotExist) || err == nil && q.r.Status != qaRunning {
		// A crash between finishing the run and removing the pointer, or a
		// deleted run folder, must not lock every later command.
		if rmErr := os.Remove(q.active); rmErr != nil && !os.IsNotExist(rmErr) {
			return rmErr
		}
		return fmt.Errorf("%w: run %s is finished or missing, pointer cleared", errQAStale, b)
	}
	if err != nil {
		return fmt.Errorf("active QA run %s: %w; remove %s to discard it", b, err, q.active)
	}
	if err = qaBase(q.r.Base); err != nil {
		return err
	}
	return nil
}
func qaRunID() string { return time.Now().UTC().Format("20060102-150405.000000000") + "-" + nonce() }
func (q *qaProject) start(name string, video bool) error {
	return q.startRun(name, video, qaRunID())
}
func (q *qaProject) startRun(name string, video bool, id string) error {
	if _, e := os.Stat(q.active); !os.IsNotExist(e) {
		if err := q.resume(); !errors.Is(err, errQAStale) {
			return errors.New("QA run already active, use qa run status or qa run finish")
		}
	}
	now := time.Now().UTC()
	q.r = qaRun{Schema: 2, Runner: version, Environment: os.Getenv("OKO_QA_ENVIRONMENT"), ID: id, Name: name, Started: now, Build: qaBuild(), Base: q.cfg.Base, Status: qaRunning, Roles: q.cfg.Roles, Role: q.cfg.Roles[0], Screens: q.cfg.Screens, Video: q.cfg.Video || video, Mask: q.cfg.Mask}
	for _, dir := range []string{"evidence", "bugs"} {
		if err := os.MkdirAll(filepath.Join(q.dir(), dir), 0700); err != nil {
			return err
		}
	}
	if err := q.save(); err != nil {
		return err
	}
	return writeActions(q.active, []byte(q.r.ID))
}
func (q *qaProject) begin(c qaCase) error {
	if !qaID.MatchString(c.ID) {
		return errors.New("invalid case ID")
	}
	if q.current() != nil {
		return errors.New("finish the current case first")
	}
	for _, prev := range q.r.Cases {
		if prev.ID == c.ID {
			return fmt.Errorf("case %s already attempted in this run", c.ID)
		}
	}
	q.r.Label = ""
	q.r.Role = q.r.Roles[0]
	res := qaResult{ID: c.ID, Title: c.Title, Priority: c.Priority, Feature: c.Feature, Requirements: c.Requirements}
	if i := len(q.r.Cases); i < len(q.r.Plan) {
		if q.r.Plan[i].ID != c.ID {
			return errors.New("case differs from frozen plan")
		}
		res = q.r.Plan[i]
	}
	res.Status = qaRunning
	q.outputs = map[string]string{}
	q.r.Cases = append(q.r.Cases, res)
	return q.saveAttempt()
}
func (q *qaProject) current() *qaResult {
	n := len(q.r.Cases)
	if n == 0 || q.r.Cases[n-1].Status != qaRunning {
		return nil
	}
	return &q.r.Cases[n-1]
}
func (q *qaProject) end() error {
	c := q.current()
	if c == nil {
		return errors.New("no active case")
	}
	q.closeObservers()
	c.Status = qaPending
	stepIndex := 0
	for _, e := range q.r.Events {
		if e.Case != c.ID {
			continue
		}
		stepIndex++
		if e.Status != qaPass {
			if c.Failure == "" {
				c.Phase = e.Phase
				c.Reason = qaCause(e)
				c.Failure = qaFailure(e, stepIndex)
			}
			c.Status = qaFail
		}
		if e.Step.isCheck() && e.Phase == "test" {
			c.Checks++
		}
	}
	if c.Status != qaFail && c.Checks > 0 {
		c.Status = qaPass
	}
	q.classify(c)
	q.r.Label = ""
	return q.saveAttempt()
}
func (q *qaProject) profile(role string) string { return "qa-" + fingerprint(q.root+q.r.ID+role) }
func (q *qaProject) shutdown() error {
	for _, role := range q.r.Roles {
		name := q.profile(role)
		dir := filepath.Join(q.home, "profiles", name)
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		}
		prof, err := chrome.Load(name)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		_, err = stopBrowser(ctx, prof)
		cancel()
		if err != nil {
			return err
		}
		if prof.Dir == dir {
			if err = os.RemoveAll(dir); err != nil {
				return err
			}
		}
	}
	return nil
}
func (q *qaProject) finish() error {
	if current := q.current(); current != nil {
		if q.r.Automated {
			current.Status = qaPending
			current.Reason = "interrupted"
		} else if err := q.end(); err != nil {
			return err
		}
	}
	q.closeObservers()
	for len(q.r.Cases) < len(q.r.Plan) {
		next := q.r.Plan[len(q.r.Cases)]
		next.Status = qaPending
		next.Reason = "not started"
		q.r.Cases = append(q.r.Cases, next)
	}
	if err := q.shutdown(); err != nil {
		return err
	}
	now := time.Now().UTC()
	q.r.Finished = &now
	q.r.Status = qaPass
	if len(q.r.Cases) == 0 {
		q.r.Status = qaPending
	}
	for _, c := range q.r.Cases {
		if c.Status == qaFail || c.Status == qaBlocked {
			q.r.Status = qaFail
			break
		}
		if c.Status != qaPass {
			q.r.Status = qaPending
		}
	}
	if err := q.save(); err != nil {
		return err
	}
	if err := os.Remove(q.active); err != nil {
		return err
	}
	if err := q.reports(); err != nil {
		return err
	}
	if err := printJSON(map[string]any{"run": q.r.ID, "status": q.r.Status, "cases": q.r.Cases, "report": filepath.Join(q.dir(), "report.html")}); err != nil {
		return err
	}
	if q.r.Status != qaPass {
		return fmt.Errorf("QA run %s", q.r.Status)
	}
	return nil
}
func (q *qaProject) resolve(raw string) (string, error) {
	base, err := url.Parse(q.r.Base)
	if err != nil {
		return "", err
	}
	u, err := base.Parse(raw)
	if err != nil || u.User != nil || originOf(u.String()) != originOf(q.r.Base) || strings.Contains(raw, `\`) {
		return "", errors.New("navigation outside the configured QA origin refused")
	}
	return u.String(), nil
}
func (q *qaProject) role(role string) error {
	if !slices.Contains(q.r.Roles, role) {
		return fmt.Errorf("role %q is not configured", role)
	}
	q.r.Role = role
	return nil
}

func (st qaSpec) isCheck() bool {
	return st.Action == "assert" || st.WaitText != "" || st.WaitGone != "" || st.WaitURL != ""
}
