# sluice

Split tunneling for [Tailscale's Mullvad add-on](https://tailscale.com/kb/1258/mullvad-exit-nodes),
as a menu bar app for macOS and a tray app for Linux.

Tailscale can send all of a device's traffic through a Mullvad exit node, or none of it. sluice lets
you choose by **site** (domain, IP address or range) and by **app**, while the regular Tailscale app
keeps running as it is. There are two modes:

| Mode | Through Mullvad | Direct |
|---|---|---|
| **Include** | only what you list | everything else |
| **Exclude** | everything else | only what you list |

Each mode has its own list, so switching never turns a list into its opposite. In both modes, your
LAN, your tailnet and `localhost` are always direct.

## Getting started

You need Go (the version in `go.mod`) and a tailnet with the Mullvad add-on.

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

Then, from the icon's menu:

1. **Sign in to Tailscale.** sluice joins your tailnet as a device of its own, `sluice-<hostname>`.
2. **Give that device Mullvad access**, in the admin console under Mullvad VPN, or with a `nodeAttrs`
   entry in the policy file. It counts as one Mullvad device, in addition to the computer it runs on.
3. Choose an exit location, edit your list, and turn split tunneling on.

Everything is also available from the command line; see `sluice help`.

### Rules

| Site rule | Matches |
|---|---|
| `example.com` | the domain and its subdomains |
| `*.example.com` | subdomains only |
| `=example.com` | exactly this name |
| `203.0.113.7`, `203.0.113.0/24`, `2001:db8::/32` | connections made to an IP address |

IP rules apply when a program connects to an address. They are not compared with the addresses that
a domain resolves to: finding out would take a DNS lookup outside the tunnel.

An app rule is the path of a program or `.app` bundle, or just a name like `firefox`. A `.app`
includes its helper processes. Pick from the running programs in the settings window, or type it.

## What works for which apps

| | macOS | Linux |
|---|---|---|
| Apps that follow the system proxy settings (browsers, most desktop apps) | site and app rules | site and app rules |
| Apps with their own proxy setting | point them at `127.0.0.1:19840` | same |
| Everything else, including UDP | not supported | `sluice run -- app`: always through Mullvad |

**`sluice run -- COMMAND`** starts a program with all its traffic in the tunnel, whatever the rules.

- On Linux it gets its own network namespace with no way out except the tunnel. No root is needed,
  but the system must allow unprivileged user namespaces; Ubuntu 24.04 and later restrict them with
  AppArmor. An app that hands over to an already running instance, as browsers do, must be closed
  first. Inside, there is no LAN, tailnet, host `localhost` or IPv6, and `sudo` does not work.
- On macOS (and with `--proxy` on Linux) it sets `HTTPS_PROXY` and friends. Most command line tools
  honor them, but nothing forces a program to.

**Why not every app on macOS?** Capturing another app's traffic takes a NetworkExtension
(`NETransparentProxyProvider`). Apple only allows that in a system extension signed with an approved
entitlement from a paid developer account, which a build-it-yourself app cannot have. The proxy
approach works for any build. A signed extension could later feed the same rule engine and tunnel.

## How it works

```
 browser ── PAC file ─┬─ DIRECT ───────────────────────────────► internet
                      │                     ┌─ direct ──────────► internet
                      └─► loopback proxy ───┤
                          (rules + app)     └─┐
 sluice run ── TUN ── userspace netstack ─────┴─► tsnet node ══► Mullvad exit ─► internet
                                                  (WireGuard, in-process)
 everything else, tailnet, MagicDNS ── the regular Tailscale app, untouched
```

**Tunnel.** sluice embeds [`tsnet`](https://pkg.go.dev/tailscale.com/tsnet), a full Tailscale client
with a userspace network stack. It is a separate node with its own key and its own exit node setting.
It creates no network interface and changes no routes, DNS or firewall rules, so it cannot conflict
with the Tailscale app. It needs no root. Its node accepts no incoming connections and ignores subnet
routes.

**Deciding.** The system's proxy settings point at a generated PAC file. Direct traffic never touches
sluice if the PAC file can tell from the name alone. A PAC file cannot see which app is asking, so as
soon as an app rule exists in Include mode, all traffic of proxy-aware apps passes through the local
proxy, which looks up the process behind each connection. If that fails, the connection is tunneled.

**DNS.** Programs pass names, not addresses, to the proxy. Names of tunneled sites are resolved by
Mullvad's resolver inside the tunnel, never by the host. Direct sites use the host's DNS.

**Failing closed.** If the tunnel is down, tunneled connections get an error. They are never retried
direct: the PAC file has no fallback, and tunneled dials go to the userspace stack only. (tsnet's own
`Dial` falls back to the host's network when it has no route, so sluice does not use it.) When you
change rules, or the exit changes, affected proxied connections are closed so that they reconnect the
right way. If a server stops responding, sluice moves to another one in the same location.

**Settings window.** Built with [Shirei](https://github.com/hasenj/go-shirei). It runs as a second
process, because it and the tray icon both need the main thread, and talks to the first over a unix
socket.

### Limits worth knowing

- This is split tunneling, not a system-wide kill switch. Programs that ignore the proxy settings
  connect directly, in Exclude mode too. Turning sluice off or quitting it returns traffic to normal.
- If sluice crashes, the system still points at its PAC file, which then cannot be loaded, and most
  programs fall back to direct connections. Starting it again repairs this.
- Browsers use the proxy for web traffic only. WebRTC can still reveal your address; turn off
  non-proxied UDP in the browser if that matters. Firefox must be set to "Use system proxy settings".
- The system proxy is set through GSettings and, on KDE, `kioslaverc`. On other Linux desktops, set
  the proxy by hand.
- A `socks5://` client resolves names itself, outside the tunnel. Use `socks5h://`.
- Like any Tailscale client, the embedded one sends diagnostic logs to Tailscale. Set
  `TS_NO_LOGS_NO_SUPPORT=true` to disable them.

## Files

Everything lives in `~/Library/Application Support/sluice` (macOS) or `~/.config/sluice` (Linux), or
in `$SLUICE_DIR`. It is readable only by you. `tailscale/` contains the node's private key.
`config.json` has two settings that are not in the window: `manage_system_proxy` and `proxy_port`.

To remove sluice, quit it, delete that directory, and remove the device from your tailnet.

## Development

```sh
make test    # vet and unit tests
make cross   # all platforms, without cgo; macOS builds then lack the menu bar icon
```

| Package | |
|---|---|
| `internal/rules` | rule matching, in Go and as a PAC file |
| `internal/tunnel` | the tsnet node, exit selection and failover, in-tunnel DNS |
| `internal/proxy` | HTTP and SOCKS5 proxy |
| `internal/proc` | which program owns a connection |
| `internal/sandbox` | `sluice run` on Linux |
| `internal/sysproxy` | system proxy settings, with backup and restore |
| `internal/app`, `internal/ipc` | the main process and its socket |
| `internal/tray`, `internal/gui` | menu and settings window |

`SLUICE_GUI_PNG=dir go test ./internal/gui` renders the settings window to images without opening it.
`SLUICE_DEBUG=1` writes the Tailscale client's log to `tailscale/debug.log` in the config directory.
Set `SLUICE_DIR` to try things without touching your real configuration.
