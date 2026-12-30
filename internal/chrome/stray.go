package chrome

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Strays. A Chrome oko started but that never answered (macOS holding a
// freshly installed browser at its first-launch check, a start that hung) has
// no launch record and may hold no profile lock, so neither the reaper nor
// 'oko down' would ever see it, and each next command started one more. The
// one exception to "nothing is inferred from command lines": a process is a
// stray of this profile only when the OS reports its executable as a browser
// oko would launch AND its command line names this profile's own user-data
// dir. No other program, and no browser on another dir, can match both.

// browserExes are the executables oko may have launched, as the OS reports
// them; dirs holds the directory of the browser in use, whose wrapper script
// (Linux) runs the binary beside it (see launchedExe).
func browserExes() (exes, dirs map[string]bool) {
	exes, dirs = map[string]bool{}, map[string]bool{}
	if bin, err := ChromePath(); err == nil {
		exes[resolveExe(bin)] = true
		dirs[filepath.Dir(resolveExe(bin))] = true
	}
	for _, c := range chromeInstalls {
		exes[resolveExe(c)] = true
	}
	return exes, dirs
}

// DirPIDs lists the browser processes (not Chrome's helpers) running on this
// profile's user-data dir, answering or not.
func (p *Profile) DirPIDs() []int {
	out, err := exec.Command("ps", "-axww", "-o", "pid=,command=").Output()
	if err != nil {
		return nil
	}
	flag := "--user-data-dir=" + p.UserDataDir()
	exes, dirs := browserExes()
	var pids []int
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		i := strings.IndexByte(line, ' ')
		if i < 0 {
			continue
		}
		cmd := line[i+1:]
		j := strings.Index(cmd, flag)
		if j < 0 || strings.Contains(cmd, " --type=") {
			continue
		}
		if rest := cmd[j+len(flag):]; rest != "" && rest[0] != ' ' {
			continue // a longer dir that starts with ours
		}
		pid, err := strconv.Atoi(line[:i])
		if err != nil || pid <= 0 || pid == os.Getpid() {
			continue
		}
		if _, _, exe, err := osIdentity(pid); err != nil || !(exes[exe] || dirs[filepath.Dir(exe)]) {
			continue
		}
		pids = append(pids, pid)
	}
	return pids
}

// SignalDir sends sig to every browser on this profile's dir (see DirPIDs);
// false when there was none.
func (p *Profile) SignalDir(sig syscall.Signal) bool {
	sent := false
	for _, pid := range p.DirPIDs() {
		if syscall.Kill(pid, sig) == nil {
			sent = true
		}
	}
	return sent
}

// KillDir ends every browser on this profile's dir: SIGTERM, then SIGKILL
// for whatever is left after grace. It reports whether any was there.
func (p *Profile) KillDir(grace time.Duration) bool {
	if !p.SignalDir(syscall.SIGTERM) {
		return false
	}
	for end := time.Now().Add(grace); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if len(p.DirPIDs()) == 0 {
			return true
		}
	}
	p.SignalDir(syscall.SIGKILL)
	for i := 0; i < 30 && len(p.DirPIDs()) > 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	return true
}

func (p *Profile) launchLockPath() string { return filepath.Join(p.Dir, "launch.lock") }

// launchLock serializes starts on the profile, so one command never takes
// another's browser, still starting, for a stray.
func (p *Profile) launchLock(ctx context.Context) (func(), error) {
	return p.fileLock(ctx, p.launchLockPath(), "is starting the browser")
}

// TabLock serializes picking and creating tabs on the profile. Without it two
// sessions starting together both see the same blank tab as free, and one
// finds the other's page in its tab. Hold it until the claim is saved.
func (p *Profile) TabLock(ctx context.Context) (func(), error) {
	return p.fileLock(ctx, filepath.Join(p.Dir, "tabs.lock"), "is opening a tab")
}

func (p *Profile) fileLock(ctx context.Context, path, doing string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return func() { _ = f.Close() }, nil
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, fmt.Errorf("profile %s: another command %s: %w", p.Name, doing, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}
