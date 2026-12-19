package kumaimport

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"github.com/farravid/farranest/internal/notify"
)

// planChannel turns a Kuma notification into a shoutrrr URL. The URL carries
// the provider's credentials; the caller seals it before storing it.
func planChannel(n Notification, names map[string]bool) (Item, PlannedChannel) {
	kind := str(n.Config["type"])
	it := Item{KumaID: n.ID, Name: n.Name, Kind: kind, Notes: []Note{}}
	note := func(code, value string) { it.Notes = append(it.Notes, Note{code, value}) }
	conv := providers[kind]
	if conv == nil {
		return skip(it, "no_equivalent"), PlannedChannel{}
	}
	raw, ok := conv(config(n.Config), note)
	if !ok {
		return skip(it, "missing_fields"), PlannedChannel{}
	}
	if notify.ValidateShoutrrrURL(raw) != nil {
		// The error can quote the credentials: the reason alone is reported.
		return skip(it, "invalid"), PlannedChannel{}
	}
	name := strings.TrimSpace(n.Name)
	if name == "" {
		name = kind
	}
	if names[strings.ToLower(name)] {
		return skip(it, "duplicate"), PlannedChannel{}
	}
	if !n.Active {
		note("channel_disabled", "")
	}
	it.Action, it.As = "create", notify.ShoutrrrScheme(raw)
	return it, PlannedChannel{Name: name, URL: raw, Enabled: n.Active}
}

type config map[string]any

func (c config) s(key string) string { return str(c[key]) }

func (c config) b(key string) bool {
	switch v := c[key].(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v == "true" || v == "1"
	}
	return false
}

// httpBase splits a server URL into host[:port][/path] and whether it is plain HTTP.
func httpBase(raw string) (host string, plain bool, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false, false
	}
	return u.Host + strings.TrimRight(u.Path, "/"), u.Scheme == "http", true
}

func shURL(scheme string, user *url.Userinfo, hostPath string, q url.Values) string {
	u := url.URL{Scheme: scheme, User: user, Host: hostPath}
	if i := strings.IndexByte(hostPath, '/'); i >= 0 {
		u.Host, u.Path = hostPath[:i], hostPath[i:]
	}
	u.RawQuery = q.Encode()
	return u.String()
}

type converter func(c config, note func(code, value string)) (string, bool)

// providers maps Kuma's notification types (server/notification-providers in
// Uptime Kuma 2.5) to shoutrrr URLs. Field names are Kuma's.
var providers = map[string]converter{
	"ntfy": func(c config, note func(string, string)) (string, bool) {
		host, plain, ok := httpBase(c.s("ntfyserverurl"))
		topic := c.s("ntfytopic")
		if !ok || topic == "" {
			return "", false
		}
		q := url.Values{}
		if plain {
			q.Set("disabletls", "yes")
		}
		if p, err := strconv.Atoi(c.s("ntfyPriority")); err == nil && p >= 1 && p <= 5 {
			q.Set("priority", strconv.Itoa(p))
		}
		var user *url.Userinfo
		switch c.s("ntfyAuthenticationMethod") {
		case "usernamePassword":
			user = url.UserPassword(c.s("ntfyusername"), c.s("ntfypassword"))
		case "accessToken":
			q.Set("token", c.s("ntfyaccesstoken"))
		default:
			// Kuma before the method selector: a username means basic auth.
			if c.s("ntfyusername") != "" {
				user = url.UserPassword(c.s("ntfyusername"), c.s("ntfypassword"))
			}
		}
		return shURL("ntfy", user, host+"/"+url.PathEscape(topic), q), true
	},
	"telegram": func(c config, note func(string, string)) (string, bool) {
		token, chat := c.s("telegramBotToken"), c.s("telegramChatID")
		if token == "" || chat == "" {
			return "", false
		}
		if th := c.s("telegramMessageThreadID"); th != "" {
			chat += ":" + th
		}
		q := url.Values{"chats": {chat}}
		if c.b("telegramSendSilently") {
			q.Set("notification", "no")
		}
		if srv := c.s("telegramServerUrl"); srv != "" && srv != "https://api.telegram.org" {
			q.Set("apiurl", srv)
		}
		// url.User would escape the ":" of the bot token, which shoutrrr reads raw.
		return "telegram://" + token + "@telegram?" + q.Encode(), true
	},
	"discord": func(c config, note func(string, string)) (string, bool) {
		u, err := url.Parse(c.s("discordWebhookUrl"))
		if err != nil {
			return "", false
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 4 || parts[len(parts)-3] != "webhooks" {
			return "", false
		}
		q := url.Values{}
		if name := c.s("discordUsername"); name != "" {
			q.Set("username", name)
		}
		if th := c.s("threadId"); th != "" {
			q.Set("thread_id", th)
		}
		return shURL("discord", url.User(parts[len(parts)-1]), parts[len(parts)-2], q), true
	},
	"slack": func(c config, note func(string, string)) (string, bool) {
		u, err := url.Parse(c.s("slackwebhookURL"))
		if err != nil || u.Host != "hooks.slack.com" {
			return "", false
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) != 4 || parts[0] != "services" {
			return "", false
		}
		q := url.Values{}
		if name := c.s("slackusername"); name != "" {
			q.Set("botname", name)
		}
		if icon := c.s("slackiconemo"); icon != "" {
			q.Set("icon", icon)
		}
		if c.s("slackchannel") != "" {
			note("option_ignored", "slackchannel")
		}
		return shURL("slack", url.UserPassword("hook", strings.Join(parts[1:], "-")), "webhook", q), true
	},
	"smtp": func(c config, note func(string, string)) (string, bool) {
		host, from := c.s("smtpHost"), c.s("smtpFrom")
		var to []string
		for _, k := range []string{"smtpTo", "smtpCC", "smtpBCC"} {
			for _, a := range strings.Split(c.s(k), ",") {
				if a = strings.TrimSpace(a); a != "" {
					to = append(to, a)
				}
			}
		}
		if host == "" || from == "" || len(to) == 0 {
			return "", false
		}
		if c.s("smtpCC") != "" || c.s("smtpBCC") != "" {
			// shoutrrr has one recipient list: copies become plain recipients.
			note("copies_as_recipients", "")
		}
		port := c.s("smtpPort")
		if port == "" {
			port = "25"
		}
		q := url.Values{"fromaddress": {from}, "toaddresses": {strings.Join(to, ",")}, "encryption": {"Auto"}}
		if c.b("smtpSecure") {
			q.Set("encryption", "ImplicitTLS")
			q.Set("usestarttls", "no")
		}
		if c.b("smtpIgnoreTLSError") {
			q.Set("skiptlsverify", "yes")
		}
		var user *url.Userinfo
		if u := c.s("smtpUsername"); u != "" {
			user = url.UserPassword(u, c.s("smtpPassword"))
		} else {
			q.Set("auth", "None")
		}
		return shURL("smtp", user, host+":"+port+"/", q), true
	},
	"gotify": func(c config, note func(string, string)) (string, bool) {
		host, plain, ok := httpBase(c.s("gotifyserverurl"))
		token := c.s("gotifyapplicationToken")
		if !ok || token == "" {
			return "", false
		}
		q := url.Values{}
		if plain {
			q.Set("disabletls", "yes")
		}
		if p := c.s("gotifyPriority"); p != "" {
			q.Set("priority", p)
		}
		return shURL("gotify", nil, host+"/"+url.PathEscape(token), q), true
	},
	"pushover": func(c config, note func(string, string)) (string, bool) {
		user, token := c.s("pushoveruserkey"), c.s("pushoverapptoken")
		if user == "" || token == "" {
			return "", false
		}
		q := url.Values{}
		if d := c.s("pushoverdevice"); d != "" {
			q.Set("devices", d)
		}
		if p, err := strconv.Atoi(c.s("pushoverpriority")); err == nil && p >= -2 && p <= 1 {
			// 2 (emergency) needs retry and expire settings Kuma doesn't have.
			q.Set("priority", strconv.Itoa(p))
		}
		return shURL("pushover", url.UserPassword("Token", token), user, q), true
	},
	"webhook": func(c config, note func(string, string)) (string, bool) {
		u, err := url.Parse(c.s("webhookURL"))
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return "", false
		}
		q := u.Query()
		q.Set("template", "json")
		var headers map[string]any
		if json.Unmarshal([]byte(c.s("webhookAdditionalHeaders")), &headers) == nil {
			for k, v := range headers {
				q.Set("@"+k, str(v))
			}
		}
		if c.s("webhookCustomBody") != "" {
			note("option_ignored", "webhookCustomBody")
		}
		note("webhook_format", "")
		g := url.URL{Scheme: "generic+" + u.Scheme, User: u.User, Host: u.Host, Path: u.Path, RawQuery: q.Encode()}
		return g.String(), true
	},
	"matrix": func(c config, note func(string, string)) (string, bool) {
		host, plain, ok := httpBase(c.s("homeserverUrl"))
		token, room := c.s("accessToken"), c.s("internalRoomId")
		if !ok || token == "" || room == "" {
			return "", false
		}
		q := url.Values{"rooms": {room}}
		if plain {
			q.Set("disabletls", "yes")
		}
		return shURL("matrix", url.UserPassword("", token), host, q), true
	},
	"mattermost": func(c config, note func(string, string)) (string, bool) {
		u, err := url.Parse(c.s("mattermostWebhookUrl"))
		if err != nil || u.Host == "" {
			return "", false
		}
		i := strings.LastIndex(u.Path, "/hooks/")
		if i < 0 {
			return "", false
		}
		path := u.Host + u.Path[:i] + "/" + u.Path[i+len("/hooks/"):]
		if ch := c.s("mattermostchannel"); ch != "" {
			path += "/" + url.PathEscape(ch)
		}
		q := url.Values{}
		if u.Scheme == "http" {
			q.Set("disabletls", "yes")
		}
		if icon := c.s("mattermosticonurl"); icon != "" {
			q.Set("icon", icon)
		} else if icon := c.s("mattermosticonemo"); icon != "" {
			q.Set("icon", icon)
		}
		var user *url.Userinfo
		if name := c.s("mattermostusername"); name != "" {
			user = url.User(name)
		}
		return shURL("mattermost", user, path, q), true
	},
	"GoogleChat": func(c config, note func(string, string)) (string, bool) {
		u, err := url.Parse(c.s("googleChatWebhookURL"))
		if err != nil || u.Host != "chat.googleapis.com" {
			return "", false
		}
		u.Scheme = "googlechat"
		return u.String(), true
	},
	"pushbullet": func(c config, note func(string, string)) (string, bool) {
		token := c.s("pushbulletAccessToken")
		if token == "" {
			return "", false
		}
		return shURL("pushbullet", nil, token, nil), true
	},
}
