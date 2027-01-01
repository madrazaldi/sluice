// Command sluice routes chosen apps and sites through Mullvad, using Tailscale's
// Mullvad add-on, while the regular Tailscale app keeps doing its job.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/madrazaldi/sluice/internal/app"
	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/gui"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/proxy"
	"github.com/madrazaldi/sluice/internal/rules"
	"github.com/madrazaldi/sluice/internal/sandbox"
	"github.com/madrazaldi/sluice/internal/tray"
	"github.com/madrazaldi/sluice/internal/tunnel"
)

const usage = `sluice routes chosen apps and sites through Mullvad, next to Tailscale.

Usage:
  sluice                         start with a menu bar / tray icon
  sluice --headless              start without one
  sluice settings                open the settings window

  sluice status                  show the current state
  sluice on | off                turn split tunneling on or off
  sluice mode include|exclude    only listed items use Mullvad, or all but them
  sluice exit [COUNTRY [CITY]]   choose the exit by code, e.g. "ch zrh"
  sluice add site|app VALUE      add to the active mode's list
  sluice remove site|app VALUE   remove from it
  sluice run [--proxy] -- COMMAND [ARGS...]
                                 run a program with all its traffic in the tunnel
  sluice quit                    stop the running instance
  sluice version

"sluice run" confines the program to the tunnel on Linux. On macOS, and with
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

func run(args []string) (int, error) {
	if len(args) > 0 && args[0] == sandbox.InitArg {
		return 126, sandbox.Init(args[1:]) // returns only on failure
	}
	dir, err := config.DefaultDir()
	if err != nil {
		return 1, err
	}
	cmd := ""
	// Finder used to pass -psn_... to apps.
	if len(args) > 0 && !strings.HasPrefix(args[0], "-psn") {
		cmd, args = args[0], args[1:]
	}
	c := ipc.NewClient(config.Path(dir, ipc.SocketName))
	do := func(cmd ipc.Command) (int, error) {
		s, err := c.Do(cmd)
		if err != nil {
			return 1, err
		}
		printState(&s)
		return 0, nil
	}
	argn := func(lo, hi int) error {
		if len(args) < lo || len(args) > hi {
			return fmt.Errorf("wrong arguments; see \"sluice help\"")
		}
		return nil
	}
	switch cmd {
	case "", "--headless":
		if err := argn(0, 0); err != nil {
			return 2, err
		}
		return 0, serve(dir, cmd == "")
	case "settings":
		if _, err := status(c); err != nil {
			return 1, fmt.Errorf("%w; start it first", err)
		}
		gui.Run(c, tray.AppIcon(256))
		return 0, nil
	case "status":
		s, err := status(c)
		if err != nil {
			return 1, err
		}
		printState(&s)
		return 0, nil
	case "on", "off":
		return do(ipc.Command{Op: ipc.OpEnable, Enabled: cmd == "on"})
	case "mode":
		if err := argn(1, 1); err != nil {
			return 2, err
		}
		return do(ipc.Command{Op: ipc.OpMode, Mode: rules.Mode(args[0])})
	case "exit":
		if err := argn(0, 2); err != nil {
			return 2, err
		}
		return setExit(c, do, args)
	case "add", "remove":
		if err := argn(2, 2); err != nil {
			return 2, err
		}
		s, err := status(c)
		if err != nil {
			return 1, err
		}
		return do(ipc.Command{Op: cmd, Mode: s.Mode, Kind: args[0], Value: args[1]})
	case "run":
		return runProgram(dir, c, args)
	case "quit":
		// The reply may be lost while the process shuts down.
		c.Do(ipc.Command{Op: ipc.OpQuit})
		return 0, nil
	case "version", "--version":
		fmt.Println("sluice", version())
		return 0, nil
	case "help", "--help", "-h":
		fmt.Print(usage)
		return 0, nil
	}
	fmt.Fprint(os.Stderr, usage)
	return 2, fmt.Errorf("unknown command %q", cmd)
}

func version() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		return bi.Main.Version
	}
	return "unknown"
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

func printState(s *ipc.State) {
	text, _ := s.Summary()
	fmt.Println(text)
	t := s.Tunnel
	switch {
	case t.Phase == tunnel.NeedsLogin && t.AuthURL != "":
		fmt.Println("  sign in:     ", t.AuthURL)
	case t.Phase == tunnel.NoMullvad:
		fmt.Printf("  the device %q needs Mullvad access: %s\n", t.Node, ipc.MullvadHelpURL)
	case t.Server != "":
		fmt.Printf("  exit:         %s, %s (%s) %s\n", t.City, t.Country, t.Server, t.ExitIP)
	}
	if t.Error != "" {
		fmt.Println("  error:       ", t.Error)
	}
	fmt.Println("  mode:        ", s.Mode)
	l := s.List()
	fmt.Println("  sites:       ", strings.Join(l.Sites, ", "))
	fmt.Println("  apps:        ", strings.Join(l.Apps, ", "))
	proxied := "not set"
	switch sp := s.SystemProxy; {
	case sp.Error != "":
		proxied = sp.Error
	case sp.Active:
		proxied = "set to sluice"
	case !sp.Managed:
		proxied = "left alone (manage_system_proxy is false)"
	}
	fmt.Println("  system proxy:", proxied)
	fmt.Println("  proxy:       ", s.ProxyAddr)
}

func setExit(c *ipc.Client, do func(ipc.Command) (int, error), args []string) (int, error) {
	var e config.Exit
	if len(args) > 0 {
		e.Country = strings.ToUpper(args[0])
	}
	if len(args) > 1 {
		e.City = strings.ToUpper(args[1])
	}
	s, err := status(c)
	if err != nil {
		return 1, err
	}
	if len(s.Locations) > 0 && e.Country != "" {
		ok := false
		var valid []string
		for _, l := range s.Locations {
			if l.Code != e.Country {
				valid = append(valid, l.Code)
				continue
			}
			valid, ok = nil, e.City == ""
			for _, city := range l.Cities {
				ok = ok || city.Code == e.City
				valid = append(valid, city.Code)
			}
			break
		}
		if !ok {
			return 1, fmt.Errorf("no such location; try one of: %s", strings.Join(valid, " "))
		}
	}
	return do(ipc.Command{Op: ipc.OpExit, Exit: e})
}

func runProgram(dir string, c *ipc.Client, args []string) (int, error) {
	viaEnv := !sandbox.Supported
	if len(args) > 0 && args[0] == "--proxy" {
		viaEnv, args = true, args[1:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return 2, errors.New("usage: sluice run [--proxy] -- COMMAND [ARGS...]")
	}
	s, err := status(c)
	if err != nil {
		return 1, err
	}
	if s.Tunnel.Phase != tunnel.Connected {
		text, _ := s.Summary()
		if text == "Off" { // the switch does not matter here
			text = "connecting"
		}
		return 1, fmt.Errorf("the tunnel is not ready: %s", text)
	}
	if !viaEnv {
		return sandbox.Run(dir, args)
	}
	store, err := config.Open(dir)
	if err != nil {
		return 1, err
	}
	path, err := exec.LookPath(args[0])
	if err != nil {
		return 127, err
	}
	auth := proxy.Username + ":" + store.Token("proxy") + "@" + s.ProxyAddr
	env := os.Environ()
	for k, v := range map[string]string{
		"http_proxy": "http://" + auth, "https_proxy": "http://" + auth, "all_proxy": "socks5h://" + auth,
		"no_proxy": "localhost,127.0.0.1,::1",
	} {
		env = append(env, k+"="+v, strings.ToUpper(k)+"="+v)
	}
	return 126, syscall.Exec(path, args, env)
}
