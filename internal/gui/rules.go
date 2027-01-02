package gui

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/madrazaldi/sluice/internal/apps"
	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/ipc"
	"github.com/madrazaldi/sluice/internal/presets"
	"github.com/madrazaldi/sluice/internal/rules"

	shirei "go.hasen.dev/shirei"

	. "go.hasen.dev/shirei"
	. "go.hasen.dev/shirei/widgets"
)

type rulesPage struct {
	mode rules.Mode // bound to the control
	// switching is set while a mode change is pending. Edits wait for it, or
	// they would end up in the list of the other mode.
	switching   bool
	confirmMode bool // asking whether to switch to an empty list

	entry, entryErr string // text being entered
	search          string

	editing *rules.Rule // the rule being edited, as it was
	edited  rules.Rule
	editErr string

	hints map[string]string // by rule, for the current state

	pasting       bool
	paste         string
	pasteErr      string
	confirmImport bool
	importing     []config.Profile

	apps     ipc.Apps
	appsTime time.Time
	known    map[string]apps.App // installed programs by rule
	icons    map[string]ImageId  // by file; 0 while loading, or without one
}

// refreshApps keeps the list of programs current while it is on screen.
func (v *view) refreshApps() {
	if !every(15*time.Second, &v.appsTime) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if a, err := v.be.Apps(ctx); err == nil {
			shirei.Post(func() { v.setApps(a) })
		}
	}()
}

func (v *view) setApps(a ipc.Apps) {
	v.apps = a
	clear(v.known)
}

// find returns the installed program that an app rule stands for.
func (v *view) find(rule string) apps.App {
	a, ok := v.known[rule]
	if !ok {
		a, _ = apps.Find(v.apps.Installed, rule)
		v.known[rule] = a
	}
	return a
}

// appIcon shows a program's own icon, or a generic one.
func (v *view) appIcon(rule string) {
	if file := v.find(rule).Icon; file != "" {
		id, ok := v.icons[file]
		if !ok {
			v.icons[file] = 0
			go func() {
				if img, err := apps.LoadIcon(file); err == nil {
					id := UseImage("app:"+file, img)
					shirei.Post(func() { v.icons[file] = id })
				}
			}()
		}
		if id != 0 {
			ImageView(id, Vec2{18, 18})
			return
		}
	}
	Container(Attrs(FixSize(18, 18), Center), func() { Icon(IcoAppWindow, FontSize(14), MutedText) })
}

// appTitle splits an app rule into a name and the path that explains it.
func (v *view) appTitle(rule string) (string, string) {
	name := v.find(rule).Name
	if !strings.HasPrefix(rule, "/") {
		return cmp.Or(name, rule), "any program called " + rule
	}
	return cmp.Or(name, strings.TrimSuffix(path.Base(rule), ".app")), rule
}

func (v *view) rules() {
	v.refreshApps()
	v.modePicker()
	v.adder()
	if v.pasting {
		v.paster()
	}
	v.ruleTable()
}

func (v *view) modePicker() {
	Container(Attrs(Gap(8), Expand, MaxWidth(v.wide)), func() {
		attrs := DefaultSegmentedControlAttrs()
		attrs.Expand = true
		attrs.Disabled = v.switching
		NextAccessName("mode")
		if SegmentedControlExt(&v.mode, attrs, func() {
			SegmentedCell("Exclude", rules.Exclude)
			SegmentedCell("Include", rules.Include)
		}) && v.mode != v.s.Mode {
			if v.mode == rules.Include && !slices.ContainsFunc(v.s.Include, func(r rules.Rule) bool { return !r.Off }) {
				v.confirmMode, v.mode = true, v.s.Mode
			} else {
				v.switchMode(v.mode)
			}
		}
		text := "Only what is listed uses the exit node, plus apps that ignore the system proxy settings."
		if v.mode == rules.Exclude {
			text = "Everything uses the exit node, except what is listed."
		}
		Label(text, FontSize(12), MutedText)
	})
	if confirm(&v.confirmMode, "Switch to Include mode?",
		"Its list is empty. Until you add something, nothing that follows the system proxy settings uses the exit node.", "Switch") {
		v.switchMode(rules.Include)
	}
}

func (v *view) switchMode(m rules.Mode) {
	v.entry, v.entryErr, v.editing = "", "", nil
	// The rules shown are still those of the previous mode until the reply.
	v.switching, v.mode = true, m
	v.do(ipc.Command{Op: ipc.OpMode, Mode: m}, func(err string) {
		v.switching, v.mode = false, v.s.Mode
		v.setErr(err)
	})
}

// add submits rules. done gets the error text, or "".
func (v *view) add(list rules.List, done func(string)) {
	v.do(ipc.Command{Op: ipc.OpAdd, Mode: v.s.Mode, Rules: list}, done)
}

func (v *view) submitEntry() {
	r, err := rules.ParseRule(v.entry)
	if err != nil {
		v.entryErr = err.Error()
		return
	}
	v.add(rules.List{r}, func(err string) {
		if v.entryErr = err; err == "" {
			v.entry = ""
		}
	})
}

// adder has all the ways to add rules.
func (v *view) adder() {
	Container(Attrs(Gap(8), Expand, MaxWidth(v.wide)), func() {
		v.split(func() {
			enter := input("entry", "example.com, 203.0.113.0/24 or @firefox", v.entryErr, &v.entry)
			NextAccessName("add")
			empty := strings.TrimSpace(v.entry) == ""
			NextButtonDisabled(v.switching || empty)
			if Button(IcoPlus, "Add") || (enter && !empty && !v.switching) {
				v.submitEntry()
			}
		}, func() {
			v.appPicker()
			NextAccessName("more")
			NextButtonDisabled(v.switching)
			MenuButton(NoIcon, "More", v.moreMenu)
		})
		Label("A site includes its subdomains. \"example.com @firefox\" is a site in one app; \"!\" in front makes an exception.", FontSize(11), MutedText)
	})
	// Only macOS reports dropped files.
	var dropped rules.List
	for _, f := range GetFrameInput().DroppedFiles {
		dropped = append(dropped, rules.Rule{App: f})
	}
	if len(dropped) > 0 && !v.switching {
		v.add(dropped, v.setErr)
	}
}

func (v *view) appPicker() {
	list := v.s.List()
	seen := map[string]bool{}
	options := []SelectOption[string]{}
	option := func(rule, label string) {
		if rule != "" && !seen[rule] && list.Index(rules.Rule{App: rule}) < 0 {
			seen[rule] = true
			options = append(options, SelectOption[string]{Value: rule, Label: label})
		}
	}
	for _, r := range v.apps.Running {
		// Prefer the installed app's own rule, which covers all of its programs.
		a := v.find(r)
		title, _ := v.appTitle(r)
		option(cmp.Or(a.Rule, r), title+" · running")
	}
	for _, a := range v.apps.Installed {
		option(a.Rule, a.Name)
	}
	picked := ""
	NextAccessName("apps")
	if SelectExt(&picked, options, SelectAttrs{
		Placeholder: "Add an app…", MinWidth: 130, Filterable: true, FilterHint: "Search apps", Disabled: v.switching || len(options) == 0,
	}) && picked != "" {
		v.add(rules.List{{App: picked}}, v.setErr)
	}
}

func (v *view) moreMenu() {
	category := ""
	for i, p := range presets.All {
		if p.Category == category {
			continue
		}
		category = p.Category
		SubMenu(category, func() {
			for _, p := range presets.All[i:] {
				if p.Category == category {
					if MenuItem(NoIcon, p.Name) {
						v.run(ipc.Command{Op: ipc.OpPreset, Mode: v.s.Mode, Name: p.Name})
					}
				}
			}
		})
	}
	MenuSeparator()
	if MenuItem(IcoClipboardPaste, "Paste or import…") {
		v.pasting, v.paste, v.pasteErr = true, "", ""
	}
	if MenuItem(IcoCopy, "Copy all rules for a backup") {
		RequestTextCopy(string(v.s.Export()))
		ToastMessage("The rules of all profiles are in the clipboard. Keep them in a file.")
	}
}

// paster adds many rules at once.
func (v *view) paster() {
	v.section("Paste or import", "Sites separated by spaces, commas or lines, or a backup of your rules.", func() {
		Container(Attrs(Pad(12), Gap(10), Expand), func() {
			attrs := DefaultMultilineTextInputAttrs()
			attrs.Rows, attrs.Error = 6, v.pasteErr
			NextAccessName("paste")
			TextInputExt(&v.paste, attrs)
			Container(Attrs(Row, Gap(8)), func() {
				NextButtonType(ButtonPrimary)
				NextButtonDisabled(v.switching || strings.TrimSpace(v.paste) == "")
				NextAccessName("paste-add")
				if Button(NoIcon, "Add") {
					v.submitPaste()
				}
				NextAccessName("paste-cancel")
				if Button(NoIcon, "Cancel") {
					v.pasting = false
				}
			})
		})
	})
	names := []string{}
	for _, p := range v.importing {
		names = append(names, p.Title())
	}
	if confirm(&v.confirmImport, "Import these profiles?",
		strings.Join(names, ", ")+"\n\nProfiles of yours with the same names are replaced.", "Import") {
		v.do(ipc.Command{Op: ipc.OpImport, Profiles: v.importing}, v.pasted)
	}
}

func (v *view) pasted(err string) {
	if v.pasteErr = err; err == "" {
		v.pasting = false
	}
}

func (v *view) submitPaste() {
	profiles, list, err := config.ParseImport(v.paste)
	switch {
	case err != nil:
		v.pasteErr = err.Error()
	case profiles != nil:
		v.importing, v.confirmImport = profiles, true
	default:
		v.add(list, v.pasted)
	}
}

func (v *view) ruleTable() {
	list := v.s.List()
	q := strings.ToLower(strings.TrimSpace(v.search))
	match := func(r rules.Rule) bool {
		name := ""
		if r.App != "" {
			name, _ = v.appTitle(r.App)
		}
		return q == "" || strings.Contains(strings.ToLower(strings.Join([]string{r.Site, r.App, name, r.Note, r.Group}, "\n")), q)
	}
	off := 0
	for _, r := range list {
		if r.Off {
			off++
		}
	}
	Container(Attrs(Gap(8), Expand, MaxWidth(v.wide)), func() {
		if len(list) > 0 {
			Container(Attrs(Row, Expand, CrossMid, Gap(12)), func() {
				count := fmt.Sprintf("%d rules", len(list))
				if len(list) == 1 {
					count = "1 rule"
				}
				if off > 0 {
					count += fmt.Sprintf(", %d off", off)
				}
				Container(Attrs(Grow(1)), func() { Label(count, FontSize(12), MutedText) })
				attrs := CtrlTextInputAttrs()
				attrs.Placeholder, attrs.NoAutoFocus, attrs.Clearable, attrs.FixedWidth, attrs.MinWidth = "Search", true, true, true, 200
				NextAccessName("search")
				TextInputExt(&v.search, attrs)
			})
		}
		v.card(func() {
			shown := 0
			row := func(r rules.Rule) {
				if shown++; shown > 1 {
					HDivider()
				}
				ContainerWithKey("rule "+r.String(), Attrs(Expand), func() {
					if v.editing != nil && v.editing.Same(r) {
						v.ruleEditor()
					} else {
						v.ruleRow(list, r)
					}
				})
			}
			for _, r := range list {
				if r.Group == "" && match(r) {
					row(r)
				}
			}
			for _, g := range list.Groups() {
				var all, members rules.List // the search only hides rules
				for _, r := range list {
					if !strings.EqualFold(r.Group, g) {
						continue
					}
					if all = append(all, r); match(r) {
						members = append(members, r)
					}
				}
				if len(members) == 0 {
					continue
				}
				if shown++; shown > 1 {
					HDivider()
				}
				v.groupRow(g, all)
				for _, r := range members {
					row(r)
				}
			}
			if shown == 0 {
				text := "Nothing listed yet. Add a site or an app above, or a ready-made group from the More menu."
				if len(list) > 0 {
					text = "No rule matches the search."
				}
				Container(Attrs(Pad(14), MaxWidth(v.wide)), func() { Label(text, FontSize(12), MutedText) })
			}
		})
	})
}

func (v *view) groupRow(name string, members rules.List) {
	on := slices.ContainsFunc(members, func(r rules.Rule) bool { return !r.Off })
	ContainerWithKey("group "+name, Attrs(Row, Expand, CrossMid, Gap(10), Pad2(6, 12), UseSurface(SurfaceSubtle)), func() {
		now := on
		NextAccessName("group-" + strings.ToLower(name))
		NextAccessLabel("Use the group " + name)
		ToggleSwitchExt(&now, ToggleSwitchAttrs{Height: 16, Disabled: v.switching})
		if now != on {
			v.run(ipc.Command{Op: ipc.OpGroup, Mode: v.s.Mode, Name: name, Enabled: now})
		}
		Container(Attrs(Grow(1)), func() { Label(name, FontSize(12), FontWeight(WeightSemibold)) })
		Label(fmt.Sprint(len(members)), FontSize(11), MutedText)
		if iconAction("remove-group-"+strings.ToLower(name), "Remove the group "+name, IcoTrash2) && !v.switching {
			v.remove(members, ipc.Command{Op: ipc.OpRemoveGroup, Mode: v.s.Mode, Name: name})
		}
	})
}

// remove runs cmd, which removes list, and offers to undo it.
func (v *view) remove(list rules.List, cmd ipc.Command) {
	profile := v.s.Config.Profile.Name
	v.do(cmd, func(err string) {
		if v.setErr(err); err != "" {
			return
		}
		what := list[0].Title()
		if len(list) > 1 {
			what = fmt.Sprintf("%d rules", len(list))
		}
		var id ToastId
		id = ToastExt(ToastAttrs{Duration: 8 * time.Second, Content: func() {
			Container(Attrs(Row, CrossMid, Gap(12)), func() {
				Container(Attrs(MaxWidth(200)), func() { Label("Removed "+what, FontSize(12)) })
				if action("undo", "Undo") {
					DismissToast(id)
					if now := v.s.Config.Profile.Name; now != profile {
						v.setErr("Cannot undo: the rules were removed from another profile.")
						return
					}
					v.do(ipc.Command{Op: ipc.OpAdd, Mode: cmd.Mode, Rules: list}, v.setErr)
				}
			})
		}})
	})
}

func (v *view) ruleRow(list rules.List, r rules.Rule) {
	Container(Attrs(Row, Expand, CrossMid, Gap(10), Pad2(7, 12)), func() {
		on := !r.Off
		NextAccessName("use-" + r.String())
		NextAccessLabel("Use " + r.Title())
		CheckBoxExt(&on, "", CheckBoxAttrs{Disabled: v.switching})
		if on == r.Off {
			next := r
			next.Off = !on
			v.run(ipc.Command{Op: ipc.OpEdit, Mode: v.s.Mode, Old: &r, Rules: rules.List{next}})
		}
		title, sub := "", ""
		if r.Site != "" {
			if r.App == "" {
				Container(Attrs(FixSize(18, 18), Center), func() { Icon(IcoGlobe, FontSize(14), MutedText) })
			} else {
				v.appIcon(r.App)
			}
			switch title = r.Site; {
			case strings.HasPrefix(r.Site, "*."):
				sub = "subdomains only"
			case strings.HasPrefix(r.Site, "="):
				title, sub = r.Site[1:], "exactly this name"
			}
			if r.App != "" {
				app, _ := v.appTitle(r.App)
				title += " in " + app
			}
		} else {
			v.appIcon(r.App)
			title, sub = v.appTitle(r.App)
		}
		Container(Attrs(Grow(1), Gap(1), MaxWidth(v.wide-190), Clip), func() {
			Label(title, MaxLines(1), TextEllipsis(), when(r.Off, MutedText))
			if r.Note != "" {
				sub = strings.TrimPrefix(sub+" · "+r.Note, " · ")
			}
			if sub != "" {
				Label(sub, FontSize(11), MutedText, MaxLines(1), TextEllipsis())
			}
			if hint := v.hint(list, r); hint != "" && !r.Off {
				Label(hint, FontSize(11), ToneText(ToneWarning))
			}
		})
		if r.Except {
			Badge(NoIcon, "except", ToneAccent)
		}
		if iconAction("edit-"+r.String(), "Edit "+title, IcoPencil) && !v.switching {
			v.editing, v.edited, v.editErr = &r, r, ""
		}
		if iconAction("remove-"+r.String(), "Remove "+title, IcoTrash2) && !v.switching {
			v.remove(rules.List{r}, ipc.Command{Op: ipc.OpRemove, Mode: v.s.Mode, Rules: rules.List{r}})
		}
	})
}

// hint is List.Hint for the current list, which takes too long for every frame.
func (v *view) hint(list rules.List, r rules.Rule) string {
	h, ok := v.hints[r.String()]
	if !ok {
		if v.hints == nil {
			v.hints = map[string]string{}
		}
		h = list.Hint(r)
		v.hints[r.String()] = h
	}
	return h
}

// when applies a text style only if on is set.
func when(on bool, style TextStyleFn) TextStyleFn {
	if on {
		return style
	}
	return func(*TextStyleAttrs) {}
}

func (v *view) ruleEditor() {
	e := &v.edited
	Container(Attrs(Pad(12), Gap(8), Expand), func() {
		line := func(label, name, placeholder, err string, buf *string) {
			Container(Attrs(Row, Expand, CrossMid, Gap(8)), func() {
				Container(Attrs(FixWidth(56)), func() { Label(label, FontSize(12), MutedText) })
				input("edit-"+name, placeholder, err, buf)
			})
		}
		line("Site", "site", "any site", v.editErr, &e.Site)
		line("App", "app", "any app", "", &e.App)
		line("Note", "note", "", "", &e.Note)
		line("Group", "group", "none", "", &e.Group)
		NextAccessName("edit-except")
		CheckBox(&e.Except, "Exception: treat this as not listed")
		Container(Attrs(Row, Gap(8)), func() {
			NextButtonType(ButtonPrimary)
			NextAccessName("edit-save")
			if Button(NoIcon, "Save") {
				v.do(ipc.Command{Op: ipc.OpEdit, Mode: v.s.Mode, Old: v.editing, Rules: rules.List{*e}}, func(err string) {
					if v.editErr = err; err == "" {
						v.editing = nil
					}
				})
			}
			NextAccessName("edit-cancel")
			if Button(NoIcon, "Cancel") {
				v.editing = nil
			}
		})
	})
}
