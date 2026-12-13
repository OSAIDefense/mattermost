package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

const (
	publicPrefix = "/public/"
	pageSize     = 30
	maxFile      = 32 << 20
)

//go:embed reader.html
var pageHTML string

var view = template.Must(template.New("reader").Parse(pageHTML))
var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM))

// readerScript completes the bar's sign-in, sign-up and sign-out links with
// the exact page when they are followed: the fragment never reaches the
// server, so the server-built href (query kept, fragment lost) is only the
// no-script fallback. When a tab comes back into view it asks the shared
// status and reloads if the browser signed in or out meanwhile.
const readerScript = `(function(){function r(e){var a=e.target.closest&&e.target.closest('a[data-return]');if(a)a.href=a.getAttribute('data-return')+encodeURIComponent(location.href)}['click','auxclick','contextmenu'].forEach(function(t){document.addEventListener(t,r)});var shown=document.documentElement.getAttribute('data-signed-in');function check(){if(document.visibilityState!=='visible')return;fetch('/sso/v2/session',{credentials:'same-origin',cache:'no-store'}).then(function(s){return s.ok?s.json():null}).then(function(d){if(d&&(d.signed_in?'1':'0')!==shown)location.reload()},function(){})}document.addEventListener('visibilitychange',check);addEventListener('focus',check);addEventListener('pageshow',function(e){if(e.persisted)check()})})()`

var readerPolicy = func() string {
	sum := sha256.Sum256([]byte(readerScript))
	return "default-src 'none'; script-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
		"'; connect-src 'self'; font-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
}()

type settings struct {
	TeamName       string
	RocketOrigin   string // empty: nav shows one "Chat"; set: "Mattermost" + "Rocket.Chat"
	V2ChatOrigin   string
	V2AuthOrigin   string
	V2WWWOrigin    string
	V2ForumOrigin  string
	V2RocketOrigin string
}

type readerAPI interface {
	GetTeamByName(string) (*model.Team, *model.AppError)
	GetChannel(string) (*model.Channel, *model.AppError)
	GetPublicChannelsForTeam(string, int, int) ([]*model.Channel, *model.AppError)
	GetPostsForChannel(string, int, int) (*model.PostList, *model.AppError)
	GetPostThread(string) (*model.PostList, *model.AppError)
	GetPost(string) (*model.Post, *model.AppError)
	GetUser(string) (*model.User, *model.AppError)
	GetFileInfo(string) (*model.FileInfo, *model.AppError)
	GetFile(string) ([]byte, *model.AppError)
}

type Reader struct {
	plugin.MattermostPlugin
	published atomic.Pointer[settings]
	downloads chan struct{}
}

func (r *Reader) OnConfigurationChange() error {
	var cfg settings
	if err := r.API.LoadPluginConfiguration(&cfg); err != nil {
		r.published.Store(nil)
		return err
	}
	cfg.TeamName = strings.TrimSpace(cfg.TeamName)
	if cfg.RocketOrigin != "" && !exactHTTPSOrigin(cfg.RocketOrigin) {
		r.published.Store(nil)
		return fmt.Errorf("invalid RocketOrigin")
	}
	v2Origins := []string{cfg.V2ChatOrigin, cfg.V2AuthOrigin, cfg.V2WWWOrigin, cfg.V2ForumOrigin, cfg.V2RocketOrigin}
	if slices.ContainsFunc(v2Origins, func(origin string) bool { return origin != "" }) &&
		slices.ContainsFunc(v2Origins, func(origin string) bool { return !exactHTTPSOrigin(origin) }) {
		r.published.Store(nil)
		return fmt.Errorf("public shared authentication requires all five HTTPS origins")
	}
	r.published.Store(&cfg)
	return nil
}

func exactHTTPSOrigin(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && origin == "https://"+u.Host
}

func (r *Reader) ServeHTTP(ctx *plugin.Context, w http.ResponseWriter, req *http.Request) {
	serve(r.API, r.published.Load(), r.downloads, ctx.SessionId != "", w, req)
}

func publicTeam(api readerAPI, pub *settings) *model.Team {
	if pub == nil || pub.TeamName == "" {
		return nil
	}
	team, err := api.GetTeamByName(pub.TeamName)
	if err != nil || team == nil || team.Name != pub.TeamName || team.Type != model.TeamOpen ||
		!team.AllowOpenInvite || team.DeleteAt != 0 || team.IsGroupConstrained() || team.PolicyID != nil ||
		team.AllowedDomains != "" {
		return nil
	}
	return team
}

func validChannel(api readerAPI, pub *settings, id string) *model.Channel {
	if !model.IsValidId(id) {
		return nil
	}
	team := publicTeam(api, pub)
	if team == nil {
		return nil
	}
	channel, err := api.GetChannel(id)
	if err != nil || channel == nil || channel.Id != id || !channelIsPublic(channel, team.Id) {
		return nil
	}
	return channel
}

func channelIsPublic(channel *model.Channel, teamID string) bool {
	return channel != nil && channel.TeamId == teamID && channel.Type == model.ChannelTypeOpen &&
		channel.DeleteAt == 0 && !channel.IsGroupConstrained() && !channel.IsShared() &&
		channel.PolicyID == nil && !channel.PolicyEnforced && !channel.PolicyIsActive
}

func visiblePost(post *model.Post, channelID string) bool {
	return post != nil && post.ChannelId == channelID && post.DeleteAt == 0 &&
		post.Type == model.PostTypeDefault && post.OriginalId == ""
}

func visibleRoot(api readerAPI, id, channelID string) *model.Post {
	post, err := api.GetPost(id)
	if err != nil || !visiblePost(post, channelID) || post.Id != id || post.RootId != "" {
		return nil
	}
	return post
}

func visibleFile(api readerAPI, post *model.Post, id string) *model.FileInfo {
	if !model.IsValidId(id) || !slices.Contains(post.FileIds, id) {
		return nil
	}
	file, err := api.GetFileInfo(id)
	if err != nil || file == nil || file.Id != id || file.DeleteAt != 0 ||
		file.PostId != post.Id || file.ChannelId != post.ChannelId || file.Size < 0 || file.Size > maxFile {
		return nil
	}
	return file
}

type link struct{ Text, URL string }

// authLink is a bar control; Base (shared host only) is its URL up to the
// return value, which the page script completes when followed.
type authLink struct{ Text, Href, Base string }
type postView struct {
	ID, Author, Time, Timestamp, Thread string
	Body                                template.HTML
	Edited                              bool
	Files                               []link
}
type page struct {
	Title, ChannelURL, Native, Previous, Next string
	Website, Forum, Rocket                    string
	Index, SignedIn                           bool
	Auth                                      []authLink
	Script                                    template.JS
	Channels                                  []link
	Posts                                     []postView
}

func renderPost(api readerAPI, post *model.Post, channelURL string) postView {
	name := "Former member"
	if user, err := api.GetUser(post.UserId); err == nil && user != nil && user.DeleteAt == 0 {
		name = strings.TrimSpace(user.Nickname)
		if name == "" {
			name = user.Username
		}
	}
	var body bytes.Buffer
	// Goldmark drops raw HTML and unsafe URLs by default. CSP also blocks external embeds.
	_ = markdown.Convert([]byte(post.Message), &body)
	date := time.UnixMilli(post.CreateAt).UTC()
	root := post.RootId
	if root == "" {
		root = post.Id
	}
	result := postView{
		ID: post.Id, Author: name, Time: date.Format("2 Jan 2006, 15:04 UTC"), Timestamp: date.Format(time.RFC3339),
		Thread: channelURL + "/thread/" + root + "#post-" + post.Id, Body: template.HTML(body.String()), Edited: post.EditAt != 0,
	}
	for _, id := range post.FileIds {
		if file := visibleFile(api, post, id); file != nil {
			result.Files = append(result.Files, link{file.Name, channelURL + "/post/" + post.Id + "/file/" + id})
		}
	}
	return result
}

func serve(api readerAPI, pub *settings, slots chan struct{}, signedIn bool, w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", readerPolicy)
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	current := 0
	if raw := req.URL.Query().Get("page"); raw != "" {
		var err error
		current, err = strconv.Atoi(raw)
		if err != nil || current < 0 || current > 1_000_000 {
			http.NotFound(w, req)
			return
		}
	}
	path := strings.TrimPrefix(req.URL.Path, "/")
	parts := strings.Split(path, "/")
	data := page{
		Title: "Public Chat", Website: "https://osai-defense.zapto.org",
		Forum: "https://osai-defenders.zapto.org",
	}
	v2 := pub != nil && pub.V2ChatOrigin != "" && strings.EqualFold("https://"+req.Host, pub.V2ChatOrigin)
	if v2 {
		data.Website, data.Forum, data.Rocket = pub.V2WWWOrigin, pub.V2ForumOrigin, pub.V2RocketOrigin
	} else if pub != nil {
		data.Rocket = pub.RocketOrigin
	}
	canonical := publicPrefix
	if path == "" {
		data.Index = true
		data.Native = "/"
		if team := publicTeam(api, pub); team != nil {
			data.Native += url.PathEscape(team.Name) + "/"
			const batchSize = 100
			for i := 0; ; i++ {
				channels, err := api.GetPublicChannelsForTeam(team.Id, i, batchSize)
				if err != nil {
					http.Error(w, "Chat temporarily unavailable", 503)
					return
				}
				for _, channel := range channels {
					if channelIsPublic(channel, team.Id) {
						data.Channels = append(data.Channels, link{channel.DisplayName, publicPrefix + "channel/" + channel.Id})
					}
				}
				if len(channels) < batchSize {
					break
				}
			}
			if publicTeam(api, pub) == nil {
				http.NotFound(w, req)
				return
			}
		}

	} else {
		if len(parts) < 2 || parts[0] != "channel" {
			http.NotFound(w, req)
			return
		}
		channel := validChannel(api, pub, parts[1])
		if channel == nil {
			http.NotFound(w, req)
			return
		}
		channelURL := publicPrefix + "channel/" + channel.Id
		canonical = channelURL
		data.Title = channel.DisplayName
		teamURL := "/" + url.PathEscape(pub.TeamName)
		data.Native = teamURL + "/channels/" + url.PathEscape(channel.Name)
		switch {
		case len(parts) == 2:
			list, err := api.GetPostsForChannel(channel.Id, current, pageSize)
			if err != nil || list == nil {
				http.Error(w, "Chat temporarily unavailable", 503)
				return
			}
			if len(list.Order) >= pageSize {
				data.Next = pageLink(canonical, current+1)
			}
			for _, id := range list.Order {
				post := list.Posts[id]
				if !visiblePost(post, channel.Id) || post.Id != id ||
					(post.RootId != "" && visibleRoot(api, post.RootId, channel.Id) == nil) {
					continue
				}
				data.Posts = append(data.Posts, renderPost(api, post, channelURL))
			}
		case len(parts) == 4 && parts[2] == "thread" && model.IsValidId(parts[3]):
			root := visibleRoot(api, parts[3], channel.Id)
			if root == nil {
				http.NotFound(w, req)
				return
			}
			list, err := api.GetPostThread(root.Id)
			if err != nil || list == nil {
				http.Error(w, "Chat temporarily unavailable", 503)
				return
			}
			// A thread page only accepts replies to the already-authorized root.
			canonical += "/thread/" + root.Id
			data.Native = teamURL + "/pl/" + root.Id
			data.ChannelURL = channelURL
			var replies []*model.Post
			for _, id := range list.Order {
				post := list.Posts[id]
				if visiblePost(post, channel.Id) && post.Id == id && post.RootId == root.Id {
					replies = append(replies, post)
				}
			}
			slices.SortFunc(replies, func(a, b *model.Post) int {
				if a.CreateAt < b.CreateAt {
					return -1
				}
				if a.CreateAt > b.CreateAt {
					return 1
				}
				return strings.Compare(a.Id, b.Id)
			})
			start := current * pageSize
			if start > len(replies) {
				http.NotFound(w, req)
				return
			}
			end := min(start+pageSize, len(replies))
			if end < len(replies) {
				data.Next = pageLink(canonical, current+1)
			}
			data.Posts = append(data.Posts, renderPost(api, root, channelURL))
			for _, post := range replies[start:end] {
				data.Posts = append(data.Posts, renderPost(api, post, channelURL))
			}
		case len(parts) == 6 && parts[2] == "post" && parts[4] == "file" && model.IsValidId(parts[3]):
			serveFile(api, pub, slots, w, req, channel.Id, parts[3], parts[5])
			return
		default:
			http.NotFound(w, req)
			return
		}
		if validChannel(api, pub, channel.Id) == nil {
			http.NotFound(w, req)
			return
		}
	}
	if current > 0 {
		data.Previous = pageLink(canonical, current-1)
	}
	if !signedIn {
		data.Native = ""
	}
	if v2 {
		// The shared form and sign-out live on this host; return to this exact page.
		ret := pub.V2ChatOrigin + canonical
		if req.URL.RawQuery != "" {
			ret += "?" + req.URL.RawQuery
		}
		shared := func(text, path string) authLink {
			base := pub.V2ChatOrigin + "/sso/v2/" + path + "?return="
			return authLink{text, base + url.QueryEscape(ret), base}
		}
		if signedIn {
			data.Auth = []authLink{{Text: "Account", Href: pub.V2ChatOrigin + "/sso/v2/account"}, shared("Sign out", "signout")}
		} else {
			data.Auth = []authLink{shared("Sign in", "signin")}
		}
		data.Script = readerScript
		data.SignedIn = signedIn
	} else if !signedIn {
		data.Auth = []authLink{{Text: "Sign in", Href: "/sso/signin?return=" + url.QueryEscape(pageLink(canonical, current))}}
	}
	var buf bytes.Buffer
	if err := view.Execute(&buf, data); err != nil {
		http.Error(w, "Chat temporarily unavailable", 503)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	if req.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = buf.WriteTo(w)
}

func pageLink(path string, page int) string {
	if page == 0 {
		return path
	}
	return path + "?page=" + strconv.Itoa(page)
}

func authorizedFile(api readerAPI, channelID, postID, fileID string) *model.FileInfo {
	post, err := api.GetPost(postID)
	if err != nil || !visiblePost(post, channelID) || post.Id != postID ||
		(post.RootId != "" && visibleRoot(api, post.RootId, channelID) == nil) {
		return nil
	}
	return visibleFile(api, post, fileID)
}

func serveFile(api readerAPI, pub *settings, slots chan struct{}, w http.ResponseWriter, req *http.Request, channelID, postID, fileID string) {
	info := authorizedFile(api, channelID, postID, fileID)
	if info == nil {
		http.NotFound(w, req)
		return
	}
	var content []byte
	if req.Method == http.MethodGet {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "Downloads temporarily busy", 503)
			return
		}
		data, err := api.GetFile(fileID)
		if err != nil || int64(len(data)) != info.Size {
			http.NotFound(w, req)
			return
		}
		content = data
	}
	current := authorizedFile(api, channelID, postID, fileID)
	if current == nil || current.Size != info.Size || current.UpdateAt != info.UpdateAt ||
		validChannel(api, pub, channelID) == nil {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": info.Name}))
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
	if req.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(content)
}

func main() {
	plugin.ClientMain(&Reader{downloads: make(chan struct{}, 2)})
}
