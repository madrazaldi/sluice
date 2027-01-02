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

![The overview: what goes through the exit node and around it, with both public addresses](docs/overview.png)

## Installing

Download a package from the [releases](https://github.com/madrazaldi/sluice/releases), or build it.
You also need the Tailscale app.

| | |
|---|---|
| macOS | `brew tap madrazaldi/sluice https://github.com/madrazaldi/sluice`, then `brew install --cask sluice`; or unzip `sluice-macos.zip` |
| Debian, Ubuntu | `sudo apt install ./sluice-VERSION-linux-amd64.deb` |
| Fedora | `sudo dnf install ./sluice-VERSION-linux-amd64.rpm` |
| Arch | `makepkg -si` in `packaging/aur` |
| From source | `make app` on macOS, `make install-linux` on Linux. Needs Go (the version in `go.mod`), the Xcode command line tools on macOS, and on Linux a C compiler and [these packages](#building-on-linux) |

Releases that are not notarized by Apple are blocked at first: open the app once, then allow it in System
Settings → Privacy & Security. GNOME needs the AppIndicator extension to show tray icons.

Turn on an exit node in Tailscale, and choose "Open sluice…" from its icon. It starts in Exclude mode
with an empty list, which changes nothing, not even the system proxy settings.

On Linux, only the window needs a desktop with OpenGL. `sluice` itself is a static program that also runs on
servers.

Everything is also available from the command line; see `sluice help`.

## Rules

| Rule | Matches |
|---|---|
| `example.com` or `www.example.com` | the domain and its subdomains |
| `*.example.com` | subdomains only |
| `=example.com` | exactly this name |
| `203.0.113.7`, `203.0.113.0/24`, `2001:db8::/32` | connections made to an IP address |
| `@firefox`, `@/usr/bin/curl`, `@/Applications/Firefox.app` | an app |
| `example.com @firefox` | the site, but only in that app |
| `!mail.example.com`, `!@firefox` | an exception: treated as not listed |

If several rules match a connection, the one for the **most specific site** decides. For the same site,
a rule that names the app goes first, then exceptions. Rules for a whole app decide only if no site rule
does. The window and `sluice test --app firefox example.com` tell which rule decides, and why.

IP rules apply when a program connects to an address. They are not compared with the addresses that
a domain resolves to.

An app is the path of a program or `.app` bundle, or just a name like `firefox`. A `.app` includes its
helper processes. Flatpak and Snap apps are recognized by their names.

Rules can be switched off, have notes, and form groups that are switched together. There are ready-made
groups for services that load from several domains (`sluice preset`).

**Profiles** are separate sets of rules, for example for work and travel. A network can activate one when
you join it. You can also choose to split only on networks that you trust; anywhere else, everything uses
the exit node.

## What works for which apps

| | macOS | Linux |
|---|---|---|
| Apps that follow the system proxy settings (browsers, most desktop apps) | site and app rules | site and app rules |
| Apps with their own proxy setting | point them at `127.0.0.1:19840` | same |
| Everything else, including UDP | always the exit node | in Exclude mode, app rules with the helper; otherwise the exit node, or `sluice run -- app` to go around it |

So without the helper, in **Include** mode, apps that ignore the system proxy settings use the exit node
although they are not listed. In Exclude mode, sluice warns about listed apps that do.

**The helper** (Linux, optional) lets app and IP rules cover all traffic of a program, also if it runs
already: `sudo sluice helper install`. It is a small service that runs as root. It puts the listed
programs into control groups and marks their packets with nftables the way Tailscale marks its own. It
needs the `nft` command, systemd and Tailscale's default (kernel) networking.

The helper does not see the names of sites, and it notices a new program only after a moment. So that
nothing leaves the exit node by mistake, it does not act

- in Exclude mode, while there is an exception for a site, like `!bank.com`, or apps are listed and there
  is an exception for an app, like `!@firefox`;
- in Include mode, while an app or a site is listed by name. Only IP rules work with it there.

The settings and `sluice doctor` say so then. When sluice stops, for whatever reason, the helper undoes
everything.

**`sluice run -- COMMAND`** starts a program that goes around the exit node, whatever the rules.
With `--follow-rules`, your rules apply to it instead.

- On Linux this covers all its traffic, through a network namespace of its own. No root is needed, but
  the system must allow unprivileged user namespaces. Ubuntu 24.04 and later restrict them with
  AppArmor; the .deb package contains a profile that allows it for sluice. An app that hands over to an
  already running instance, as browsers do, must be closed first. Inside, there is no host `localhost`,
  the tailnet is only reachable with `--follow-rules`, and `sudo` does not work.
- On macOS (and with `--proxy` on Linux) it sets `HTTPS_PROXY` and friends. Most command line tools
  honor them, but nothing forces a program to.

**Why not every app on macOS?** Capturing another app's traffic takes a NetworkExtension
(`NETransparentProxyProvider`). Outside of the App Store, Apple only allows that in a notarized system
extension from a paid developer account, which a build-it-yourself app cannot have.

**Why no Windows?** While an exit node is on, Tailscale's firewall there blocks everything that does not
go through Tailscale, except for Tailscale itself and the local network. A socket tied to the network
card, which is what sluice relies on, is blocked too. Getting around that would mean weakening
Tailscale's firewall.

**Other desktops.** sluice sets the system proxy through GSettings and, on KDE Plasma 5 and 6,
`kioslaverc`. Elsewhere, for example with a tiling window manager or Xfce, start programs from an
environment with `eval "$(sluice env)"`, or point them at `127.0.0.1:19840`. In such programs all
connections come to sluice, which applies the rules.

## How it works

```
 browser ── PAC file ─┬─ DIRECT ─────────────────┐
                      │                  ┌───────┴─► system routes ─► Tailscale ══► exit node
                      └─► loopback proxy ┤
                          (rules + app)  └─► socket tied to Wi-Fi/Ethernet ──► internet
                                                  ▲
 sluice run ── TUN ── userspace netstack ─────────┤
 helper ── marked packets ────────────────────────┘

 everything else ── system routes ─► Tailscale ══► exit node
```

**Going around the exit node.** An exit node works through routes that lead everything into Tailscale's
interface. A socket tied to the physical interface (`SO_BINDTODEVICE` on Linux, `IP_BOUND_IF` on macOS)
ignores those routes, and any program may tie its own sockets. So without the helper, sluice needs no
root, and changes no routes, DNS or firewall rules.

**Deciding.** While an exit node is on, the system's proxy settings point at a generated PAC file. It
answers `DIRECT` for traffic that uses the exit node, which then never touches sluice. The rest goes to
the local proxy. A PAC file cannot see which app is asking, so if the answer depends on that, the
proxy decides by looking up the process behind the connection. If that fails, the exit node is used.
Settings of yours are restored as soon as there is nothing to split.

**DNS.** Names of sites that go around the exit node are looked up with your network's own DNS servers,
so that you get nearby servers; you can choose others, also with DNS over TLS. If they do not answer, the
system is asked, which means the exit node's provider; sluice then says so, and you can forbid it. All
other names are resolved by the system, through Tailscale. Names and subnets that belong to your tailnet
are left to Tailscale too.

**Seeing what happens.** The Activity page lists the latest connections that came to sluice, with the rule
that decided, and can ask programs to send it all of them. This is kept in memory only. "Check now" and
`sluice verify` ask 1.1.1.1 which public address each of the two ways has; nothing is sent there
otherwise. Once a day, released versions ask GitHub for a newer one, unless you turn that off.

**Following Tailscale.** sluice watches the client through its local API and only ever reads from it.

**When something fails,** traffic stays on the exit node. A connection that cannot be made one way is
never retried the other way, and if sluice crashes, programs cannot load the PAC file and connect
normally, which means through the exit node.

**Settings window.** Built with [Fyne](https://fyne.io). It is a program of its own, `sluice-window`, because
it needs the graphics libraries of a desktop, and because it and the tray icon both need the main thread of
their process. It talks to `sluice` over a unix socket.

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
- A `socks5://` client resolves names itself, so domain rules do not match. Use `socks5h://`.

## Files

Everything lives in `~/Library/Application Support/sluice` (macOS) or `~/.config/sluice` (Linux), or
in `$SLUICE_DIR`, including the log. It is readable only by you.

`sluice doctor` looks for common problems. If sluice was killed and the system proxy settings are still
changed, start it again or run `sluice restore`.

To remove sluice, run `sluice uninstall --purge`, and `sudo sluice helper uninstall` if you installed the
helper. Then delete the program.

## Development

```sh
make test    # vet and unit tests
make cross   # all platforms, without cgo and the window; macOS builds then lack the menu bar icon
```

<a name="building-on-linux"></a>On Debian and Ubuntu, the window is built with
`gcc libgl1-mesa-dev libgles2-mesa-dev xorg-dev libwayland-dev libxkbcommon-dev`.
On Fedora these are `gcc mesa-libGL-devel mesa-libGLES-devel libXcursor-devel libXrandr-devel libXinerama-devel libXi-devel
libXxf86vm-devel wayland-devel libxkbcommon-devel`.

| Package | |
|---|---|
| `internal/rules` | rule matching, in Go and as a PAC file |
| `internal/bypass` | connections and DNS around the exit node |
| `internal/tailnet` | the state of the Tailscale client |
| `internal/proxy` | HTTP and SOCKS5 proxy |
| `internal/proc` | which program owns a connection |
| `internal/sandbox` | `sluice run` on Linux |
| `internal/helper` | the root helper on Linux |
| `internal/sysproxy` | system proxy settings, with backup and restore |
| `internal/app`, `internal/ipc` | the main process and its socket |
| `internal/tray`, `internal/gui` | menu and settings window |
| `cmd/sluice-window` | the program of the settings window |

`SLUICE_GUI_PNG=dir go test ./internal/gui` renders the settings window to images without opening it.
`SLUICE_TEST_LIVE_BYPASS=1 go test ./internal/bypass` uses the real network.
Pushing a tag like `v1.2.3` builds and publishes a release. `.github/workflows/release.yml` lists the
secrets that make it sign and notarize the macOS app.
Set `SLUICE_DIR` to try things without touching your real configuration.

## License

[MIT](LICENSE). The window contains the [Inter](https://rsms.me/inter/) font
([OFL](internal/gui/assets/fonts/LICENSE)) and [Lucide](https://lucide.dev) icons
([ISC](internal/gui/assets/icons/LICENSE)).
