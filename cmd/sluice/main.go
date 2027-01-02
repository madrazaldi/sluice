// Command sluice adds split tunneling to Tailscale's exit nodes: chosen apps and
// sites go around the exit node, or are the only ones to use it.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/madrazaldi/sluice/internal/app"
	"github.com/madrazaldi/sluice/internal/autostart"
	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/helper"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/logfile"
	"github.com/madrazaldi/sluice/internal/presets"
	"github.com/madrazaldi/sluice/internal/proxy"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/sandbox"
	"github.com/madrazaldi/sluice/internal/tray"
	"github.com/madrazaldi/sluice/internal/version"
)

const usage = `sluice splits traffic between Tailscale's exit node and your normal connection.
Connect and choose the exit node in Tailscale.

Usage:
  sluice                         start with a menu bar / tray icon
  sluice --headless              start without one
  sluice settings                open the window
  sluice quit                    stop the running instance

State:
  sluice status [--json]         show the current state
  sluice watch [--json]          show it again whenever it changes
  sluice verify                  compare the public addresses of both ways
  sluice test [--app APP] [--connect] SITE
                                 explain where a connection goes, and why
  sluice activity [--json]       list the latest connections
  sluice doctor [--json]         look for problems
  sluice log                     print where the log file is

Rules:
  sluice on | off                turn split tunneling on or off
  sluice pause [MINUTES]         use the exit node for everything for a while (default 15)
  sluice resume
  sluice mode include|exclude    only listed items use the exit node, or all but them
  sluice rules                   list the rules of the active mode
  sluice add | remove [--mode MODE] RULE...
                                 a RULE is SITE, @APP, or "SITE @APP" for a site in one
                                 app; "!" in front makes it an exception
  sluice preset [NAME]           add a ready-made group of sites, or list them
  sluice group NAME on|off|remove
  sluice profile [NAME]          switch to another set of rules, or list them
  sluice profile add|rename|remove NAME
  sluice export [FILE]           write the rules of all profiles
  sluice import FILE             read them, or a list of sites; "-" is the standard input

Programs that ignore the system proxy settings:
  sluice run [--follow-rules] [--proxy] -- COMMAND [ARGS...]
                                 run a program around the exit node, or by the rules
  sluice env                     print proxy variables, for: eval "$(sluice env)"
  sluice helper install|uninstall|status
                                 catch the traffic of listed apps (Linux, as root)

Installation:
  sluice autostart on|off        start at login
  sluice restore                 put back the system proxy settings after a crash
  sluice uninstall [--purge]     undo what sluice has set up, and delete its settings
  sluice version

"sluice run" covers all of the program's traffic on Linux. On macOS, and with
--proxy, it only sets proxy environment variables, which the program may ignore.
`

func main() {
	log.SetFlags(log.LstdFlags)
	code, err := run(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "sluice:", err)
		code = max(code, 1)
	}
	os.Exit(code)
}

// errUsage is returned for arguments that make no sense.
var errUsage = errors.New("wrong arguments; see \"sluice help\"")

// cli runs one command.
type cli struct {
	dir  string
	c    *ipc.Client
	args []string
	out  io.Writer
}

func run(args []string) (int, error) {
	if len(args) > 0 && args[0] == sandbox.InitArg {
		return 126, sandbox.Init(args[1:]) // returns only on failure
	}
	cmd := ""
	// Finder used to pass -psn_... to apps.
	if len(args) > 0 && !strings.HasPrefix(args[0], "-psn") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "version", "--version":
		fmt.Println("sluice", version.String())
		return 0, nil
	case "help", "--help", "-h":
		fmt.Print(usage)
		return 0, nil
	case "helper": // as root, without a config of its own
		return 0, helper.Main(args)
	}
	dir, err := config.DefaultDir()
	if err != nil {
		return 1, err
	}
	c := &cli{dir: dir, c: ipc.NewClient(config.Path(dir, ipc.SocketName)), args: args, out: os.Stdout}
	code, err := c.run(cmd)
	if errors.Is(err, errUsage) {
		code = 2
	}
	return code, err
}

// flags parses the options fs of the command, and checks the number of
// arguments that are left.
func (c *cli) flags(fs *flag.FlagSet, lo, hi int) error {
	fs.SetOutput(io.Discard)
	if fs.Parse(c.args) != nil || fs.NArg() < lo || fs.NArg() > hi {
		return errUsage
	}
	c.args = fs.Args()
	return nil
}

func (c *cli) do(cmd ipc.Command) (int, error) {
	s, err := c.c.Do(cmd)
	if err != nil {
		return 1, err
	}
	c.printState(&s)
	return 0, nil
}

func (c *cli) json(v any) (int, error) {
	e := json.NewEncoder(c.out)
	e.SetIndent("", "  ")
	return 0, e.Encode(v)
}

func (c *cli) run(cmd string) (int, error) {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	asJSON := false
	ctx := context.Background()
	switch cmd {
	case "status", "watch", "activity", "doctor":
		fs.BoolVar(&asJSON, "json", false, "")
		if err := c.flags(fs, 0, 0); err != nil {
			return 2, err
		}
	case "", "--headless", "settings", "quit", "verify", "on", "off", "resume", "rules", "env", "restore", "log":
		if err := c.flags(fs, 0, 0); err != nil {
			return 2, err
		}
	}
	switch cmd {
	case "", "--headless":
		return 0, serve(c.dir, cmd == "")
	case "settings":
		if _, err := status(c.c); err != nil {
			return 1, fmt.Errorf("%w; start it first", err)
		}
		window, err := app.Window()
		if err != nil {
			return 1, err
		}
		return 1, syscall.Exec(window, []string{window}, append(os.Environ(), "SLUICE_DIR="+c.dir))
	case "quit":
		// The reply may be lost while the process shuts down.
		c.c.Do(ipc.Command{Op: ipc.OpQuit})
		return 0, nil

	case "status":
		s, err := status(c.c)
		if err != nil {
			return 1, err
		}
		if asJSON {
			return c.json(s)
		}
		c.printState(&s)
		return 0, nil
	case "watch":
		var rev uint64
		last := ""
		for {
			s, err := c.c.State(ctx, rev)
			if err != nil {
				return 1, err
			}
			if s.Rev == rev {
				continue
			}
			rev = s.Rev
			if asJSON { // one line each, for scripts and status bars
				if err := json.NewEncoder(c.out).Encode(s); err != nil {
					return 1, err
				}
				continue
			}
			text, _ := s.Summary()
			if text == last {
				continue
			}
			last = text
			if _, err := fmt.Fprintln(c.out, time.Now().Format("15:04:05"), text); err != nil {
				return 1, err
			}
		}
	case "verify":
		s, err := c.c.Do(ipc.Command{Op: ipc.OpVerify})
		if err != nil {
			return 1, err
		}
		v := s.Verified
		if v == nil {
			return 1, errors.New("the network or the exit node changed during the check; try again")
		}
		fmt.Fprintln(c.out, "as the system routes:", addressText(v.Exit))
		fmt.Fprintln(c.out, "normal connection:   ", addressText(v.Direct))
		if !v.OK() {
			return 1, errors.New("there are not two working ways to the internet")
		}
		return 0, nil
	case "test":
		app := fs.String("app", "", "")
		connect := fs.Bool("connect", false, "")
		if err := c.flags(fs, 1, 1); err != nil {
			return 2, err
		}
		r, err := c.c.Test(ctx, c.args[0], *app, *connect)
		if err != nil {
			return 1, err
		}
		c.printRoute(r)
		return 0, nil
	case "activity":
		list, err := c.c.Activity(ctx)
		if err != nil {
			return 1, err
		}
		if asJSON {
			return c.json(list)
		}
		w := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
		for _, e := range list {
			fmt.Fprintf(w, "%s\t%s\t%s:%s\t%s\t%s\n", e.Time.Local().Format("15:04:05"), way(e.Bypass), e.Host, e.Port, rules.AppName(e.App), cmp.Or(e.Error, e.Reason))
		}
		return 0, w.Flush()
	case "doctor":
		return c.doctor(ctx, asJSON)
	case "log":
		fmt.Fprintln(c.out, config.Path(c.dir, logfile.Name))
		return 0, nil

	case "on", "off":
		return c.do(ipc.Command{Op: ipc.OpEnable, Enabled: cmd == "on"})
	case "pause":
		if err := c.flags(fs, 0, 1); err != nil {
			return 2, err
		}
		n := 15
		if len(c.args) == 1 {
			var err error
			if n, err = strconv.Atoi(c.args[0]); err != nil || n < 1 {
				return 2, errUsage
			}
		}
		return c.do(ipc.Command{Op: ipc.OpPause, Minutes: n})
	case "resume":
		return c.do(ipc.Command{Op: ipc.OpPause})
	case "mode":
		if err := c.flags(fs, 1, 1); err != nil {
			return 2, err
		}
		return c.do(ipc.Command{Op: ipc.OpMode, Mode: rules.Mode(c.args[0])})
	case "rules":
		s, err := status(c.c)
		if err != nil {
			return 1, err
		}
		for _, r := range s.List() {
			line := r.String()
			if r.Off {
				line += "  (off)"
			}
			if r.Group != "" {
				line += "  [" + r.Group + "]"
			}
			if r.Note != "" {
				line += "  # " + r.Note
			}
			fmt.Fprintln(c.out, line)
		}
		return 0, nil
	case "add", "remove":
		mode := fs.String("mode", "", "")
		// 0.1 had "add site X" and "add app X".
		if len(c.args) == 2 && c.args[0] == "site" {
			c.args = c.args[1:]
		} else if len(c.args) == 2 && c.args[0] == "app" {
			c.args = []string{"@" + c.args[1]}
		}
		if err := c.flags(fs, 1, 1000); err != nil {
			return 2, err
		}
		list, err := parseRules(c.args)
		if err != nil {
			return 2, err
		}
		m, err := c.mode(*mode)
		if err != nil {
			return 1, err
		}
		return c.do(ipc.Command{Op: cmd, Mode: m, Rules: list})
	case "preset":
		if err := c.flags(fs, 0, 1); err != nil {
			return 2, err
		}
		if len(c.args) == 0 {
			w := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
			for _, p := range presets.All {
				fmt.Fprintf(w, "%s\t%s\t%s\n", p.Name, p.Category, strings.Join(p.Sites, " "))
			}
			return 0, w.Flush()
		}
		m, err := c.mode("")
		if err != nil {
			return 1, err
		}
		return c.do(ipc.Command{Op: ipc.OpPreset, Mode: m, Name: c.args[0]})
	case "group":
		if err := c.flags(fs, 2, 2); err != nil {
			return 2, err
		}
		op := ipc.OpGroup
		switch c.args[1] {
		case "on", "off":
		case "remove":
			op = ipc.OpRemoveGroup
		default:
			return 2, errUsage
		}
		m, err := c.mode("")
		if err != nil {
			return 1, err
		}
		return c.do(ipc.Command{Op: op, Mode: m, Name: c.args[0], Enabled: c.args[1] == "on"})
	case "profile":
		return c.profile()
	case "export":
		if err := c.flags(fs, 0, 1); err != nil {
			return 2, err
		}
		s, err := status(c.c)
		if err != nil {
			return 1, err
		}
		if len(c.args) == 1 && c.args[0] != "-" {
			return 0, os.WriteFile(c.args[0], s.Export(), 0o600)
		}
		_, err = c.out.Write(s.Export())
		return 0, err
	case "import":
		return c.importRules()

	case "run":
		return c.runProgram()
	case "env":
		auth, err := c.proxyAuth(false)
		if err != nil {
			return 1, err
		}
		for _, e := range withProxy(nil, auth) {
			k, v, _ := strings.Cut(e, "=")
			fmt.Fprintf(c.out, "export %s='%s'\n", k, v)
		}
		return 0, nil

	case "autostart":
		if err := c.flags(fs, 1, 1); err != nil {
			return 2, err
		}
		if c.args[0] != "on" && c.args[0] != "off" {
			return 2, errUsage
		}
		if _, err := status(c.c); err == nil {
			_, err = c.c.Do(ipc.Command{Op: ipc.OpAutostart, Enabled: c.args[0] == "on"})
			return 0, err
		}
		if c.args[0] == "off" {
			return 0, autostart.Disable()
		}
		self, err := os.Executable()
		if err != nil {
			return 1, err
		}
		return 0, autostart.Enable(self)
	case "restore":
		left, err := app.Restore(c.dir)
		if err != nil {
			return 1, err
		}
		if len(left) > 0 {
			return 1, errOutOfReach(left)
		}
		return 0, nil
	case "uninstall":
		purge := fs.Bool("purge", false, "")
		if err := c.flags(fs, 0, 0); err != nil {
			return 2, err
		}
		return c.uninstall(*purge)
	}
	fmt.Fprint(os.Stderr, usage)
	return 2, fmt.Errorf("unknown command %q", cmd)
}

// mode returns the given mode, or the active one.
func (c *cli) mode(m string) (rules.Mode, error) {
	s, err := status(c.c)
	return cmp.Or(rules.Mode(m), s.Mode), err
}

// parseRules reads rules from arguments. An app may follow its site as an
// argument of its own, so that quotes are optional.
func parseRules(args []string) (out rules.List, err error) {
	for i := 0; i < len(args); i++ {
		text := args[i]
		if !strings.Contains(text, "@") && i+1 < len(args) && strings.HasPrefix(args[i+1], "@") {
			i++
			text += " " + args[i]
		}
		r, err := rules.ParseRule(text)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

func (c *cli) profile() (int, error) {
	switch len(c.args) {
	case 0:
		s, err := status(c.c)
		if err != nil {
			return 1, err
		}
		for _, n := range s.ProfileNames() {
			mark := " "
			if n == s.Title() {
				mark = "*"
			}
			fmt.Fprintln(c.out, mark, n)
		}
		return 0, nil
	case 1:
		return c.do(ipc.Command{Op: ipc.OpProfile, Name: c.args[0]})
	case 2:
		ops := map[string]string{"add": ipc.OpAddProfile, "rename": ipc.OpRenameProfile, "remove": ipc.OpRemoveProfile}
		if op := ops[c.args[0]]; op != "" {
			return c.do(ipc.Command{Op: op, Name: c.args[1]})
		}
	}
	return 2, errUsage
}

func (c *cli) importRules() (int, error) {
	if len(c.args) != 1 {
		return 2, errUsage
	}
	read := func() ([]byte, error) { return os.ReadFile(c.args[0]) }
	if c.args[0] == "-" {
		read = func() ([]byte, error) { return io.ReadAll(os.Stdin) }
	}
	b, err := read()
	if err != nil {
		return 1, err
	}
	profiles, list, err := config.ParseImport(string(b))
	if err != nil {
		return 1, err
	}
	if profiles != nil {
		return c.do(ipc.Command{Op: ipc.OpImport, Profiles: profiles})
	}
	m, err := c.mode("")
	if err != nil {
		return 1, err
	}
	return c.do(ipc.Command{Op: ipc.OpAdd, Mode: m, Rules: list})
}

func (c *cli) doctor(ctx context.Context, asJSON bool) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	list, err := c.c.Doctor(ctx)
	if err != nil {
		return 1, err
	}
	code := 0
	for _, k := range list {
		if k.Level == ipc.Bad {
			code = 1
		}
	}
	if asJSON {
		_, err := c.json(list)
		return code, err
	}
	w := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	for _, k := range list {
		mark := map[ipc.Level]string{ipc.Good: "✓", ipc.Info: "·", ipc.Warn: "!", ipc.Bad: "✗"}[k.Level]
		fmt.Fprintf(w, "%s %s\t%s\n", mark, k.Name, k.Detail)
		if k.Fix != "" {
			fmt.Fprintf(w, "\t→ %s\n", k.Fix)
		}
	}
	return code, w.Flush()
}

func errOutOfReach(left []string) error {
	return fmt.Errorf("the proxy settings of %s are out of reach now, but were changed by sluice; "+
		"enable the network service, or log in to that desktop, and try again", strings.Join(left, ", "))
}

// uninstall undoes everything outside of the program itself.
func (c *cli) uninstall(purge bool) (int, error) {
	if _, err := status(c.c); err == nil {
		c.c.Do(ipc.Command{Op: ipc.OpQuit})
		for range 100 {
			if _, err := status(c.c); err != nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	// It holds the lock until the settings are restored.
	left, err := app.Restore(c.dir)
	for range 50 {
		if !errors.Is(err, app.ErrRunning) {
			break
		}
		time.Sleep(100 * time.Millisecond)
		left, err = app.Restore(c.dir)
	}
	if err != nil {
		return 1, err
	}
	if err := autostart.Disable(); err != nil {
		return 1, err
	}
	if len(left) > 0 { // the backup is in the directory that --purge deletes
		return 1, errOutOfReach(left)
	}
	fmt.Fprintln(c.out, "The system proxy settings are as before, and sluice does not start at login.")
	if purge {
		for _, name := range app.Files {
			if err := os.RemoveAll(filepath.Join(c.dir, name)); err != nil {
				return 1, err
			}
		}
		os.Remove(c.dir) // unless something else is in it
		fmt.Fprintln(c.out, "Deleted the settings in", c.dir)
	} else {
		fmt.Fprintln(c.out, "The settings in", c.dir, "were kept; --purge deletes them.")
	}
	if (&helper.Client{Path: helper.Socket}).Available() {
		fmt.Fprintln(c.out, "The helper is still installed. To remove it, run: sudo sluice helper uninstall")
	}
	self, _ := os.Executable()
	fmt.Fprintln(c.out, "Now remove the program:", cmp.Or(rules.Bundle(self), self))
	return 0, nil
}

func serve(dir string, icon bool) error {
	a, err := app.New(dir)
	if errors.Is(err, app.ErrRunning) && icon {
		// Launched again, e.g. from the Applications folder: show the window.
		_, err := ipc.NewClient(config.Path(dir, ipc.SocketName)).Do(ipc.Command{Op: ipc.OpSettings})
		return err
	}
	if err != nil {
		return err
	}
	if l, err := logfile.Open(config.Path(dir, logfile.Name), 1<<20); err != nil {
		log.Printf("no log file: %v", err)
	} else {
		defer l.Close()
		log.SetOutput(io.MultiWriter(os.Stderr, l))
	}
	if f, err := os.OpenFile(config.Path(dir, app.CrashName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		debug.SetCrashOutput(f, debug.CrashOptions{})
		f.Close()
	}
	log.Printf("sluice %s started", version.String())
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	if !icon || !tray.Available {
		if icon {
			log.Print("this build has no menu bar icon; use the command line or \"sluice settings\"")
		}
		return a.Run(ctx)
	}
	// The tray needs the main thread and ends the process's event loop only
	// after the system settings were restored.
	trayCtx, closeTray := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- a.Run(ctx)
		closeTray()
	}()
	tray.Run(trayCtx, a, cancel)
	cancel()
	return <-done
}

func status(c *ipc.Client) (ipc.State, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.State(ctx, 0)
}

func addressText(a ipc.Address) string {
	if a.Error != "" {
		return a.Error
	}
	return strings.TrimSuffix(a.IP+" ("+a.Country+")", " ()")
}

func way(bypass bool) string {
	if bypass {
		return "normal"
	}
	return "exit"
}

func (c *cli) printRoute(r ipc.Route) {
	line := func(k, v string) { fmt.Fprintf(c.out, "  %-10s %s\n", k+":", v) }
	if r.Bypass {
		fmt.Fprintln(c.out, r.Host, "goes around the exit node")
	} else {
		fmt.Fprintln(c.out, r.Host, "is routed by the system, as usual")
	}
	line("because", r.Reason)
	if r.DependsOnApp {
		line("note", "this depends on the app; try --app")
	}
	line("DNS", r.DNS)
	if r.Proxied {
		line("browsers", "connect through sluice, which decides")
	} else {
		line("browsers", "connect by themselves")
	}
	switch {
	case r.Error != "":
		line("tried", r.Error)
	case r.Tried:
		line("tried", fmt.Sprintf("connected to %s in %d ms", r.Address, r.Millis))
	}
}

func (c *cli) printState(s *ipc.State) {
	line := func(k, v string) { fmt.Fprintf(c.out, "  %-13s %s\n", k+":", v) }
	text, _ := s.Summary()
	fmt.Fprintln(c.out, text)
	switch t := s.Tailscale; {
	case t.Exit != "":
		line("exit node", strings.TrimSuffix(t.Exit+", "+t.City+", "+t.Country, ", , "))
	case t.Error != "":
		line("error", t.Error)
	case t.OffersExit:
		line("note", "this computer offers itself as an exit node, so it cannot use one")
	}
	if s.Problem != "" {
		line("problem", s.Problem)
	}
	for _, w := range s.Warnings {
		line("warning", w.Title)
	}
	if len(s.Profiles) > 0 {
		line("profile", s.Title())
	}
	line("mode", string(s.Mode))
	var sites, apps []string
	for _, r := range s.List() {
		if r.Off {
			continue
		}
		if r.Site != "" {
			sites = append(sites, r.String())
		} else {
			apps = append(apps, r.String())
		}
	}
	line("sites", strings.Join(sites, ", "))
	line("apps", strings.Join(apps, ", "))
	proxied := "not set"
	switch sp := s.SystemProxy; {
	case sp.Error != "":
		proxied = sp.Error
	case sp.Active:
		proxied = "set to sluice"
	case !sp.Managed:
		proxied = "left alone (manage_system_proxy is false)"
	}
	line("system proxy", proxied)
	if s.Helper.Active {
		line("helper", "in use")
	}
	line("proxy", s.ProxyAddr)
	if s.Update != nil {
		line("update", s.Update.Version+" is available: "+s.Update.URL)
	}
}

// proxyAuth returns "user:password@host:port" for the proxy. If bypass is set,
// these credentials send everything around the exit node.
func (c *cli) proxyAuth(bypass bool) (string, error) {
	s, err := status(c.c)
	if err != nil || !bypass {
		return s.ProxyAddr, err
	}
	store, err := config.Open(c.dir)
	if err != nil {
		return "", err
	}
	return proxy.Username + ":" + store.Token("proxy") + "@" + s.ProxyAddr, nil
}

func (c *cli) runProgram() (int, error) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	viaEnv := fs.Bool("proxy", false, "")
	follow := fs.Bool("follow-rules", false, "")
	if c.flags(fs, 1, 1<<20) != nil {
		return 2, errors.New("usage: sluice run [--follow-rules] [--proxy] -- COMMAND [ARGS...]")
	}
	if !*viaEnv && sandbox.Supported {
		if _, err := status(c.c); err != nil {
			return 1, err
		}
		return sandbox.Run(c.dir, c.args, *follow)
	}
	auth, err := c.proxyAuth(!*follow)
	if err != nil {
		return 1, err
	}
	path, err := exec.LookPath(c.args[0])
	if err != nil {
		return 127, err
	}
	return 126, syscall.Exec(path, c.args, withProxy(os.Environ(), auth))
}

// withProxy returns env with the proxy variables pointing at auth, which is
// "host:port", perhaps after "user:password@". Existing ones are removed: many programs use the
// first of two entries with the same name.
func withProxy(env []string, auth string) []string {
	vars := map[string]string{
		"http_proxy": "http://" + auth, "https_proxy": "http://" + auth, "all_proxy": "socks5h://" + auth,
		"no_proxy": "localhost,127.0.0.1,::1",
	}
	env = slices.DeleteFunc(slices.Clone(env), func(e string) bool {
		k, _, _ := strings.Cut(e, "=")
		_, ok := vars[strings.ToLower(k)]
		return ok
	})
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		v := vars[k]
		env = append(env, k+"="+v, strings.ToUpper(k)+"="+v)
	}
	return env
}
