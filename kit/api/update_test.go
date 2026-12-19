package api

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPanelApproval(t *testing.T) {
	dir := t.TempDir()
	command := filepath.Join(dir, "denbox")
	write := func(name, data string) { must(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0700)) }
	write("revision", strings.Repeat("b", 40)+"\n")
	write("denbox", `#!/bin/sh
cd "$(dirname "$0")" || exit 1
case "$1" in
  pending) if [ -f pending ]; then cat pending; fi ;;
  apply)
    printf '%s %s\n' "$2" "$DENBOX_EXPECTED_STORE" >> calls
    while [ ! -e release ]; do sleep 0.02; done
    if [ -f fail ]; then exit 65; fi
    echo "$2" > revision
    rm pending ;;
  *) exit 64 ;;
esac
`)
	app := New(Options{ApplyCommand: command, StateDir: dir, SS: "true", Service: []string{"true"}})
	server := httptest.NewServer(app)
	defer server.Close()
	f := fixture{server: server}
	state := func() Update {
		t.Helper()
		code, body := f.call(t, "GET", "/state", nil, true)
		var data struct{ Update Update }
		if code != 200 || json.Unmarshal([]byte(body), &data) != nil || data.Update.Applied == "" {
			t.Fatal(body)
		}
		return data.Update
	}
	want := target{strings.Repeat("a", 40), "/nix/store/candidate"}
	check := func(request any, expected int) {
		t.Helper()
		if code, body := f.post(t, "/apply", request); code != expected {
			t.Fatalf("got %d, want %d: %s", code, expected, body)
		}
	}
	if code, _ := newFixture(t).post(t, "/apply", want); code != 403 {
		t.Fatal("enabled by default")
	}
	if code, _ := f.call(t, "POST", "/apply", want, false); code != 403 {
		t.Fatal("missing guard")
	}
	if state().Pending != nil {
		t.Fatal("invented an update")
	}
	check(want, 409)
	write("pending", `{"revision":"`+want.Revision+`","store":"/nix/store/candidate","subject":"review","changes":["diff"],"follow":{"private":"omit"}}`)
	if got := state().Pending; got == nil || got.target != want || got.Subject != "review" || len(got.Changes) != 1 {
		t.Fatal(got)
	}
	check(nil, 400)
	check(target{"--help", want.Store}, 400)
	check(target{strings.Repeat("c", 40), want.Store}, 409)
	check(target{want.Revision, "/nix/store/other"}, 409)
	write("fail", "")
	check(want, 200)
	must(t, os.Remove(filepath.Join(dir, "revision")))
	if s := state(); !s.Applying || s.Pending == nil || s.Pending.target != want {
		t.Fatal("no progress")
	}
	write("revision", strings.Repeat("b", 40)+"\n")
	check(want, 409)
	write("release", "")
	wait := func() Update {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			if s := state(); !s.Applying {
				return s
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("still applying")
		return Update{}
	}
	if !wait().Failed {
		t.Fatal("unreported failure")
	}
	must(t, os.Remove(filepath.Join(dir, "fail")))
	check(want, 200)
	if done := wait(); done.Applied != want.Revision || done.Pending != nil || done.Failed {
		t.Fatal(done)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	must(t, err)
	if string(calls) != strings.Repeat(want.Revision+" "+want.Store+"\n", 2) {
		t.Fatalf("apply calls: %s", calls)
	}
}
