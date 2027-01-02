package chrome

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A camera is a throwaway headless profile carrying another profile's logins,
// for screenshots of many addresses without a window on the user's screen.
// Chrome's own hidden tabs do not paint, and one profile cannot run a window
// and a headless browser at once, hence a copy. It lives under ~/.oko/camera
// (never listed as a profile) and is removed when its command ends.

func camerasDir() string { return filepath.Join(Home(), "camera") }

// NewCamera makes an empty camera for p. Its name starts with this process's
// pid, so a camera whose command was killed is recognised and swept.
func (p *Profile) NewCamera() (*Profile, error) {
	sweepCameras()
	if err := os.MkdirAll(camerasDir(), 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(camerasDir(), strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		return nil, err
	}
	c := &Profile{Name: "camera", Dir: dir}
	c.State.Lang = p.State.Lang
	if p.State.Proxy != "" {
		// Never go around the proxy: that would show the real address.
		if c.viaRelay = p.RelayPort(); c.viaRelay == 0 {
			_ = os.RemoveAll(dir)
			return nil, errors.New("this profile goes through a proxy, which runs with its browser: 'oko up' first")
		}
	}
	return c, nil
}

// sweepCameras removes cameras left by commands that were killed.
func sweepCameras() {
	ents, _ := os.ReadDir(camerasDir())
	for _, e := range ents {
		pid, err := strconv.Atoi(strings.SplitN(e.Name(), "-", 2)[0])
		if err != nil || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			continue
		}
		(&Profile{Name: "camera", Dir: filepath.Join(camerasDir(), e.Name())}).RemoveCamera()
	}
}

// RemoveCamera stops whatever still runs on the camera and deletes it, logins
// included.
func (p *Profile) RemoveCamera() {
	if filepath.Dir(p.Dir) != camerasDir() {
		return
	}
	// Its helpers outlive the browser for a moment and write into the folder,
	// even bringing it back after it was deleted: end them all, wait, then
	// delete until it stays gone.
	for i := 0; i < 50; i++ {
		pids := p.cameraPIDs()
		if len(pids) == 0 {
			break
		}
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		time.Sleep(100 * time.Millisecond)
	}
	for i, gone := 0, 0; i < 30 && gone < 3; i++ {
		if _, err := os.Lstat(p.Dir); errors.Is(err, fs.ErrNotExist) {
			gone++
		} else {
			gone = 0
			_ = os.RemoveAll(p.Dir)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// cameraPIDs lists the browser and the helpers running on the camera. Unlike
// DirPIDs it goes by the command line alone: the folder's name is random and
// used once, so nothing else can carry it, while a distribution's wrapper
// script (Debian's chromium) hides which executable it is.
func (p *Profile) cameraPIDs() []int {
	out, err := exec.Command("ps", "-axww", "-o", "pid=,command=").Output()
	if err != nil {
		return nil
	}
	var pids []int
	for _, line := range strings.Split(string(out), "\n") {
		id, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
		if pid, err := strconv.Atoi(id); err == nil && pid > 1 && pid != os.Getpid() &&
			strings.Contains(cmd+" ", "--user-data-dir="+p.UserDataDir()+" ") {
			pids = append(pids, pid)
		}
	}
	return pids
}

// CopyLogins brings the site data p keeps on disk to the camera: localStorage,
// IndexedDB of the given hosts, and the cookies when cookies is set (a running
// browser is asked for them instead: its file lags and lacks session cookies).
// Missing files are fine; a fresh profile has none.
func (p *Profile) CopyLogins(to *Profile, hosts []string, cookies bool) error {
	from, dst := filepath.Join(p.UserDataDir(), "Default"), filepath.Join(to.UserDataDir(), "Default")
	paths := []string{filepath.Join("Local Storage", "leveldb")}
	if cookies {
		// Where Chrome keeps them differs by version.
		for _, f := range []string{"Cookies", "Cookies-journal"} {
			paths = append(paths, f, filepath.Join("Network", f))
		}
	}
	dbs, _ := os.ReadDir(filepath.Join(from, "IndexedDB"))
	for _, d := range dbs {
		for _, h := range hosts {
			// https_app.example.com_0.indexeddb.leveldb
			if strings.Contains(d.Name(), "_"+h+"_") {
				paths = append(paths, filepath.Join("IndexedDB", d.Name()))
				break
			}
		}
	}
	for _, f := range paths {
		if err := copyTree(filepath.Join(from, f), filepath.Join(dst, f)); err != nil {
			return err
		}
	}
	return nil
}

// copyTree copies a file or directory; files that are missing or vanish on the
// way (Chrome may be running) are skipped, and so are lock files.
func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o700)
		}
		if !d.Type().IsRegular() || d.Name() == "LOCK" {
			return nil
		}
		in, err := os.Open(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer in.Close()
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		return err
	})
}
