// Package presets has ready-made groups of sites. Many services load from
// several domains, so listing only the obvious one is not enough.
package presets

import (
	"strings"

	"github.com/madrazaldi/sluice/internal/rules"
)

// Preset is a named group of sites.
type Preset struct {
	Name     string   `json:"name"`
	Category string   `json:"category"`
	Sites    []string `json:"sites"`
}

// Rules returns the preset as rules in a group of its name.
func (p Preset) Rules() (out rules.List) {
	for _, s := range p.Sites {
		out = append(out, rules.Rule{Site: s, Group: p.Name})
	}
	return out
}

// Find returns the preset with the given name, in any case.
func Find(name string) (Preset, bool) {
	for _, p := range All {
		if strings.EqualFold(p.Name, name) {
			return p, true
		}
	}
	return Preset{}, false
}

// All presets, by category. Only domains that belong to the service are listed,
// not CDNs it shares with others.
var All = []Preset{
	{"Netflix", "Streaming", []string{"netflix.com", "netflix.net", "nflxext.com", "nflximg.com", "nflximg.net", "nflxso.net", "nflxvideo.net"}},
	{"YouTube", "Streaming", []string{"youtube.com", "youtu.be", "youtube-nocookie.com", "youtubei.googleapis.com", "googlevideo.com", "ytimg.com", "ggpht.com"}},
	{"Disney+", "Streaming", []string{"disneyplus.com", "disney-plus.net", "dssott.com", "bamgrid.com"}},
	{"Prime Video", "Streaming", []string{"primevideo.com", "amazonvideo.com", "aiv-cdn.net", "aiv-delivery.net", "pv-cdn.net", "media-amazon.com"}},
	{"Max", "Streaming", []string{"max.com", "hbomax.com", "hbo.com", "discomax.com"}},
	{"Spotify", "Streaming", []string{"spotify.com", "scdn.co", "spotifycdn.com", "spotifycdn.net"}},
	{"Twitch", "Streaming", []string{"twitch.tv", "ttvnw.net", "jtvnw.net", "twitchcdn.net", "live-video.net"}},
	{"BBC iPlayer", "Streaming", []string{"bbc.co.uk", "bbc.com", "bbci.co.uk", "bbcmedia.co.uk"}},
	{"Zoom", "Video calls", []string{"zoom.us", "zoom.com", "zoomgov.com"}},
	{"Google Meet", "Video calls", []string{"meet.google.com", "meetings.googleapis.com"}},
	{"Microsoft Teams", "Video calls", []string{"teams.microsoft.com", "teams.live.com", "teams.cloud.microsoft", "skype.com"}},
	{"Discord", "Video calls", []string{"discord.com", "discord.gg", "discordapp.com", "discordapp.net", "discord.media"}},
	{"ChatGPT", "AI tools", []string{"chatgpt.com", "openai.com", "oaistatic.com", "oaiusercontent.com"}},
	{"Claude", "AI tools", []string{"claude.ai", "claude.com", "anthropic.com", "claudeusercontent.com"}},
	{"Gemini", "AI tools", []string{"gemini.google.com", "aistudio.google.com", "generativelanguage.googleapis.com"}},
	{"PayPal", "Banking", []string{"paypal.com", "paypalobjects.com"}},
	{"Wise", "Banking", []string{"wise.com", "transferwise.com"}},
	{"Revolut", "Banking", []string{"revolut.com"}},
	{"Steam", "Gaming", []string{"steampowered.com", "steamcommunity.com", "steamcontent.com", "steamstatic.com", "steamgames.com", "steamserver.net"}},
	{"Epic Games", "Gaming", []string{"epicgames.com", "epicgames.dev", "unrealengine.com", "fortnite.com"}},
	{"PlayStation", "Gaming", []string{"playstation.com", "playstation.net", "sonyentertainmentnetwork.com"}},
	{"Xbox", "Gaming", []string{"xbox.com", "xboxlive.com", "xboxservices.com"}},
	{"GitHub", "Work", []string{"github.com", "github.io", "githubusercontent.com", "githubassets.com", "ghcr.io"}},
	{"Slack", "Work", []string{"slack.com", "slack-edge.com", "slack-msgs.com", "slackb.com"}},
}
