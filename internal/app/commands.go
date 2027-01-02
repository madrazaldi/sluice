package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/madrazaldi/sluice/internal/apps"
	"github.com/madrazaldi/sluice/internal/autostart"
	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/presets"
	"github.com/madrazaldi/sluice/internal/proc"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/tailnet"
)

// Do executes a command from a user interface.
func (a *App) Do(c ipc.Command) error {
	switch c.Op {
	case ipc.OpPause:
		if c.Minutes < 0 || c.Minutes > 7*24*60 {
			return errors.New("a pause can last up to a week")
		}
		d := time.Duration(c.Minutes) * time.Minute
		a.mu.Lock()
		a.pausedUntil = time.Now().Add(d).Round(0)
		a.mu.Unlock()
		if d > 0 {
			time.AfterFunc(d+time.Second, a.kick)
		}
	case ipc.OpInspect:
		a.mu.Lock()
		a.inspect = c.Enabled
		a.mu.Unlock()
	case ipc.OpAutostart:
		if err := setAutostart(c.Enabled); err != nil {
			return err
		}
		a.update(func(s *ipc.State) { s.Autostart = autostart.Enabled() })
		return nil
	case ipc.OpVerify:
		if a.tail.Status().Phase != tailnet.Active {
			return errors.New("no exit node is in use, so there is nothing to compare")
		}
		a.verify()
		return nil
	case ipc.OpLaunch:
		return a.launch(c.Name)
	case ipc.OpSettings:
		return a.OpenSettings()
	case ipc.OpQuit:
		a.Quit()
		return nil
	default:
		if _, err := a.store.Update(func(cfg *config.Config) error { return edit(cfg, c) }); err != nil {
			return err
		}
	}
	// Show the new settings at once; changing the system proxy takes a while.
	a.update(a.apply().describe)
	a.kick()
	return nil
}

func setAutostart(on bool) error {
	if !on {
		return autostart.Disable()
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return autostart.Enable(self)
}

// edit applies a command that changes the config. The store validates the
// result and keeps the old one if that fails.
func edit(cfg *config.Config, c ipc.Command) error {
	switch c.Op {
	case ipc.OpEnable:
		cfg.Enabled = c.Enabled
		return nil
	case ipc.OpMode:
		cfg.Mode = c.Mode
		return nil
	case ipc.OpConfigure:
		if c.Settings == nil {
			return errors.New("no settings given")
		}
		cfg.Settings = *c.Settings
		return nil
	case ipc.OpProfile:
		return cfg.Use(c.Name)
	case ipc.OpAddProfile:
		return cfg.AddProfile(c.Name)
	case ipc.OpRenameProfile:
		return cfg.RenameProfile(c.Name)
	case ipc.OpRemoveProfile:
		return cfg.RemoveProfile(c.Name)
	case ipc.OpImport:
		return cfg.Import(c.Profiles)
	}
	if !c.Mode.Valid() {
		return fmt.Errorf("unknown mode %q", c.Mode)
	}
	list := cfg.List(c.Mode)
	switch c.Op {
	case ipc.OpAdd:
		return add(list, c.Rules)
	case ipc.OpRemove:
		for _, r := range c.Rules {
			r, err := r.Normalize()
			if err != nil {
				return err
			}
			i := list.Index(r)
			if i < 0 {
				return fmt.Errorf("%s is not in the list", r)
			}
			*list = slices.Delete(*list, i, i+1)
		}
	case ipc.OpEdit:
		if c.Old == nil || len(c.Rules) != 1 {
			return errors.New("need the old and the new rule")
		}
		r, err := c.Rules[0].Normalize()
		if err != nil {
			return err
		}
		i := list.Index(*c.Old)
		if i < 0 {
			return fmt.Errorf("%s is not in the list", c.Old)
		}
		if j := list.Index(r); j >= 0 && j != i {
			return fmt.Errorf("%s is already in the list", r)
		}
		(*list)[i] = r
	case ipc.OpGroup, ipc.OpRemoveGroup:
		found := false
		*list = slices.DeleteFunc(*list, func(r rules.Rule) bool {
			mine := strings.EqualFold(r.Group, c.Name) && c.Name != ""
			found = found || mine
			return mine && c.Op == ipc.OpRemoveGroup
		})
		if !found {
			return fmt.Errorf("there is no group %q", c.Name)
		}
		for i := range *list {
			if r := &(*list)[i]; c.Op == ipc.OpGroup && strings.EqualFold(r.Group, c.Name) {
				r.Off = !c.Enabled
			}
		}
	case ipc.OpPreset:
		p, ok := presets.Find(c.Name)
		if !ok {
			return fmt.Errorf("there is no preset %q", c.Name)
		}
		return add(list, p.Rules())
	default:
		return fmt.Errorf("unknown command %q", c.Op)
	}
	return nil
}

func add(list *rules.List, more rules.List) error {
	if len(more) == 0 {
		return errors.New("nothing to add")
	}
	for _, r := range more {
		r, err := r.Normalize()
		if err != nil {
			return err
		}
		*list = list.Add(r)
	}
	return nil
}

// launch starts an installed program around the exit node.
func (a *App) launch(rule string) error {
	p, ok := apps.Find(apps.Installed(), rule)
	if !ok || len(p.Exec) == 0 {
		return fmt.Errorf("do not know how to start %s", rules.AppName(rule))
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	var out bytes.Buffer
	cmd := exec.Command(self, append([]string{"run", "--"}, p.Exec...)...)
	cmd.Env = append(os.Environ(), "SLUICE_DIR="+filepath.Dir(a.store.Path("x")))
	cmd.Stderr = &limited{b: &out, left: 4096}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			text := strings.TrimSpace(out.String())
			if i := strings.LastIndexByte(text, '\n'); i >= 0 {
				text = text[i+1:]
			}
			return fmt.Errorf("%s did not start: %w %s", p.Name, err, text)
		}
	case <-time.After(1500 * time.Millisecond): // it runs
	}
	return nil
}

// limited keeps the beginning of what is written.
type limited struct {
	b    *bytes.Buffer
	left int
}

func (l *limited) Write(p []byte) (int, error) {
	n := min(len(p), l.left)
	l.b.Write(p[:n])
	l.left -= n
	return len(p), nil
}

func (a *App) handler() http.Handler {
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		rev, _ := strconv.ParseUint(r.FormValue("rev"), 10, 64)
		reply(w, a.State(ctx, rev))
	})
	mux.HandleFunc("POST /do", func(w http.ResponseWriter, r *http.Request) {
		var c ipc.Command
		err := json.NewDecoder(r.Body).Decode(&c)
		if err == nil {
			err = a.Do(c)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reply(w, a.State(r.Context(), 0))
	})
	mux.HandleFunc("GET /apps", func(w http.ResponseWriter, r *http.Request) {
		self, _ := os.Executable()
		if b := rules.Bundle(self); b != "" {
			self = b
		}
		reply(w, ipc.Apps{
			Running:   slices.DeleteFunc(proc.Running(), func(p string) bool { return p == self }),
			Installed: apps.Installed(),
		})
	})
	mux.HandleFunc("GET /activity", func(w http.ResponseWriter, r *http.Request) { reply(w, a.proxy.History.Entries()) })
	mux.HandleFunc("GET /test", func(w http.ResponseWriter, r *http.Request) {
		res, err := a.Test(r.Context(), r.FormValue("target"), r.FormValue("app"), r.FormValue("try") != "")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reply(w, res)
	})
	mux.HandleFunc("GET /doctor", func(w http.ResponseWriter, r *http.Request) { reply(w, a.Doctor(r.Context())) })
	return mux
}
