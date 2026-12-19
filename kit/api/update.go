package api

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// The same environment revision can build a different store path when it
// follows another repository. Approve only the pair displayed by the panel.
type target struct {
	Revision string `json:"revision"`
	Store    string `json:"store"`
}

type Candidate struct {
	target
	Box     string   `json:"box"`
	Subject string   `json:"subject"`
	Built   string   `json:"built"`
	Apply   string   `json:"apply"`
	Changes []string `json:"changes"`
}

type Update struct {
	Applied  string     `json:"applied"`
	Pending  *Candidate `json:"pending"`
	Applying bool       `json:"applying"`
	Failed   bool       `json:"failed"`
}

var commitID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func (a *App) pending() (*Candidate, error) {
	text, err := run(5*time.Second, a.ApplyCommand, "pending")
	if err != nil {
		return nil, errors.New("could not read pending build")
	}
	if text == "" {
		return nil, nil
	}
	var c Candidate
	if json.Unmarshal([]byte(text), &c) != nil || !commitID.MatchString(c.Revision) || c.Store == "" {
		return nil, errors.New("invalid pending build")
	}
	return &c, nil
}

func (a *App) update() (Update, error) {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	// Activation can replace both files while the panel is polling.
	if a.applying != nil {
		return *a.applying, nil
	}
	return a.readUpdate()
}

func (a *App) readUpdate() (Update, error) {
	rev, err := os.ReadFile(filepath.Join(a.StateDir, "revision"))
	if err != nil {
		return Update{}, errors.New("could not read applied revision")
	}
	c, err := a.pending()
	return Update{Applied: strings.TrimSpace(string(rev)), Pending: c,
		Failed: c != nil && a.failed != nil && c.target == *a.failed}, err
}

func (a *App) apply(body []byte) (any, error) {
	if a.ApplyCommand == "" {
		return nil, statusError{http.StatusForbidden, errors.New("panel approval disabled")}
	}
	want, err := decode[target](body)
	if err != nil || !commitID.MatchString(want.Revision) || want.Store == "" {
		return nil, badRequest("full revision and store required")
	}
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	if a.applying != nil {
		return nil, statusError{http.StatusConflict, errors.New("already applying")}
	}
	u, err := a.readUpdate()
	if err != nil {
		return nil, err
	}
	c := u.Pending
	if c == nil || c.target != want {
		return nil, statusError{http.StatusConflict, errors.New("pending build changed, review it again")}
	}

	// Reconciliation can restart this API. Run outside its process group and
	// let the panel verify the active revision through /state after reconnecting.
	child := exec.Command(a.ApplyCommand, "apply", c.Revision)
	child.Env = append(os.Environ(), "DENBOX_EXPECTED_STORE="+c.Store)
	child.Stdout, child.Stderr = os.Stderr, os.Stderr
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		return nil, err
	}
	u.Applying, u.Failed = true, false
	a.applying = &u
	a.failed = nil
	go func() {
		err := child.Wait()
		a.updateMu.Lock()
		defer a.updateMu.Unlock()
		a.applying = nil
		if err != nil {
			log.Printf("apply %s: %v", want.Revision, err)
			a.failed = &want
		}
	}()
	return map[string]string{"applying": c.Revision}, nil
}
