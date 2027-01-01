# sluice

Split tunneling for [Tailscale exit nodes](https://tailscale.com/kb/1103/exit-nodes), including
[Mullvad's](https://tailscale.com/kb/1258/mullvad-exit-nodes), as a menu bar app for macOS and a tray
app for Linux.

With an exit node on, Tailscale sends all of a computer's internet traffic through it. sluice lets you
choose by **site** (domain, IP address or range) and by **app**. There are two modes:

| Mode | Through the exit node | Normal connection |
|---|---|---|
| **Exclude** | everything else | only what you list |
| **Include** | only what you list | everything else |

You keep using Tailscale to connect, disconnect and pick the exit node. sluice follows along: it does
nothing while no exit node is on. It is not a device in your tailnet, so it needs no sign-in and no
Mullvad device slot of its own.

Each mode has its own list, so switching never turns a list into its opposite. Your LAN and your
tailnet are not affected by either.

## Getting started

You need Go (the version in `go.mod`) and the Tailscale app.

**macOS** (also needs the Xcode command line tools):

```sh
make app
open dist/sluice.app        # or move it to /Applications first
```

**Linux**:

```sh
make install-linux          # ~/.local/bin/sluice and a launcher entry
sluice
```

GNOME needs the AppIndicator extension to show tray icons.

Then turn on an exit node in Tailscale, and choose "Edit apps and sites…" from sluice's icon. It starts
in Exclude mode with an empty list, which changes nothing.

Everything is also available from the command line; see `sluice help`.

### Rules

| Site rule | Matches |
|---|---|
| `example.com` or `www.example.com` | the domain and its subdomains |
| `*.example.com` | subdomains only |
| `=example.com` | exactly this name |
| `203.0.113.7`, `203.0.113.0/24`, `2001:db8::/32` | connections made to an IP address |

IP rules apply when a program connects to an address. They are not compared with the addresses that
a domain resolves to.

An app rule is the path of a program or `.app` bundle, or just a name like `firefox`. A `.app`
includes its helper processes. Pick from the running programs in the settings window, or type it.

## What works for which apps

| | macOS | Linux |
|---|---|---|
| Apps that follow the system proxy settings (browsers, most desktop apps) | site and app rules | site and app rules |
| Apps with their own proxy setting | point them at `127.0.0.1:19840` | same |
| Everything else, including UDP | always the exit node | the exit node, or `sluice run -- app` to go around it |

So in **Include** mode, apps that ignore the system proxy settings use the exit node although they are
not listed.

**`sluice run -- COMMAND`** starts a program that goes around the exit node, whatever the rules.

- On Linux this covers all its traffic, through a network namespace of its own. No root is needed, but
  the system must allow unprivileged user namespaces; Ubuntu 24.04 and later restrict them with
  AppArmor. An app that hands over to an already running instance, as browsers do, must be closed
  first. Inside, there is no tailnet, host `localhost` or IPv6, and `sudo` does not work.
- On macOS (and with `--proxy` on Linux) it sets `HTTPS_PROXY` and friends. Most command line tools
  honor them, but nothing forces a program to.

**Why not every app on macOS?** Capturing another app's traffic takes a NetworkExtension
(`NETransparentProxyProvider`). Apple only allows that in a system extension signed with an approved
entitlement from a paid developer account, which a build-it-yourself app cannot have.

## How it works

```
 browser ── PAC file ─┬─ DIRECT ─────────────────┐
                      │                  ┌───────┴─► system routes ─► Tailscale ══► exit node
                      └─► loopback proxy ┤
                          (rules + app)  └─► socket tied to Wi-Fi/Ethernet ──► internet
                                                  ▲
 sluice run ── TUN ── userspace netstack ─────────┘

 everything else ── system routes ─► Tailscale ══► exit node
```

**Going around the exit node.** An exit node works through routes that lead everything into Tailscale's
interface. A socket tied to the physical interface (`SO_BINDTODEVICE` on Linux, `IP_BOUND_IF` on macOS)
ignores those routes, and any program may tie its own sockets. So sluice needs no root, and changes no
routes, DNS or firewall rules.

**Deciding.** While an exit node is on, the system's proxy settings point at a generated PAC file. It
answers `DIRECT` for traffic that uses the exit node, which then never touches sluice. The rest goes to
the local proxy. A PAC file cannot see which app is asking, so if the answer depends on that, the
proxy decides by looking up the process behind the connection. If that fails, the exit node is used.

**DNS.** Names of sites that go around the exit node are looked up with your network's own DNS servers,
so that you get nearby servers. All other names are resolved by the system, through Tailscale. Names
and subnets that belong to your tailnet are left to Tailscale too.

**Following Tailscale.** sluice watches the client through its local API and only ever reads from it.

**When something fails,** traffic stays on the exit node. A connection that cannot be made one way is
never retried the other way, and if sluice crashes, programs cannot load the PAC file and connect
normally, which means through the exit node.

**Settings window.** Built with [Shirei](https://github.com/hasenj/go-shirei). It runs as a second
process, because it and the tray icon both need the main thread, and talks to the first over a unix
socket.

### Limits worth knowing

- sluice is not a kill switch. When you turn the exit node off, everything uses your normal
  connection, including sites listed in Include mode.
- A computer that offers itself as an exit node cannot use one at the same time. That is a limit of
  Tailscale.
- On Linux, turning on an exit node also cuts off local containers and your LAN, unless Tailscale may
  access them: `tailscale set --exit-node-allow-lan-access`.
- Strict reverse path filtering on Linux (`rp_filter=1`) drops the replies to connections that go around
  the exit node. sluice detects it and shows the command that fixes it.
- Other VPNs are not supported. Listed traffic goes around them as well.
- Firefox must be set to "Use system proxy settings".
- The system proxy is set through GSettings and, on KDE, `kioslaverc`. On other Linux desktops, set
  the proxy by hand.
- A `socks5://` client resolves names itself, so domain rules do not match. Use `socks5h://`.

## Files

Everything lives in `~/Library/Application Support/sluice` (macOS) or `~/.config/sluice` (Linux), or
in `$SLUICE_DIR`. It is readable only by you. `config.json` has two settings that are not in the
window: `manage_system_proxy` and `proxy_port`.

To remove sluice, quit it and delete that directory.

## Development

```sh
make test    # vet and unit tests
make cross   # all platforms, without cgo; macOS builds then lack the menu bar icon
```

| Package | |
|---|---|
| `internal/rules` | rule matching, in Go and as a PAC file |
| `internal/bypass` | connections and DNS around the exit node |
| `internal/tailnet` | the state of the Tailscale client |
| `internal/proxy` | HTTP and SOCKS5 proxy |
| `internal/proc` | which program owns a connection |
| `internal/sandbox` | `sluice run` on Linux |
| `internal/sysproxy` | system proxy settings, with backup and restore |
| `internal/app`, `internal/ipc` | the main process and its socket |
| `internal/tray`, `internal/gui` | menu and settings window |

`SLUICE_GUI_PNG=dir go test ./internal/gui` renders the settings window to images without opening it.
`SLUICE_TEST_LIVE_BYPASS=1 go test ./internal/bypass` uses the real network.
Set `SLUICE_DIR` to try things without touching your real configuration.
