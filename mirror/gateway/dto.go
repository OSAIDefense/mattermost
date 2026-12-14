package main

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Strict DTOs: every type here lists the only fields that may reach a browser. Upstream JSON is
// decoded into these and re-encoded, so unknown and sensitive fields are dropped by construction.

var idRe = regexp.MustCompile(`^[a-z0-9]{26}$`)

func validID(s string) bool { return idRe.MatchString(s) }

// allowedPostTypes are rendered; everything else (system_*, ephemeral, burn_on_read, custom_*,
// reminder, card, ...) is dropped entirely.
var allowedPostTypes = map[string]bool{"": true, "me": true, "slack_attachment": true}

type Post struct {
	ID           string        `json:"id"`
	CreateAt     int64         `json:"create_at"`
	UpdateAt     int64         `json:"update_at"`
	EditAt       int64         `json:"edit_at"`
	DeleteAt     int64         `json:"delete_at"`
	IsPinned     bool          `json:"is_pinned"`
	UserID       string        `json:"user_id"`
	ChannelID    string        `json:"channel_id"`
	RootID       string        `json:"root_id"`
	Message      string        `json:"message"`
	Type         string        `json:"type"`
	Props        PostProps     `json:"props"`
	Hashtags     string        `json:"hashtags"`
	FileIDs      []string      `json:"file_ids"`
	ReplyCount   int64         `json:"reply_count"`
	LastReplyAt  int64         `json:"last_reply_at"`
	Participants []*User       `json:"participants"`
	Metadata     *PostMetadata `json:"metadata"`
}

type PostProps struct {
	FromBot          string        `json:"from_bot,omitempty"`
	FromWebhook      string        `json:"from_webhook,omitempty"`
	OverrideUsername string        `json:"override_username,omitempty"`
	Attachments      []*Attachment `json:"attachments,omitempty"`
}

// Attachment keeps only the text of message attachments: no actions, no integration cookies,
// no images (which would make browsers fetch arbitrary URLs).
type Attachment struct {
	Fallback   string             `json:"fallback,omitempty"`
	Color      string             `json:"color,omitempty"`
	Pretext    string             `json:"pretext,omitempty"`
	AuthorName string             `json:"author_name,omitempty"`
	Title      string             `json:"title,omitempty"`
	TitleLink  string             `json:"title_link,omitempty"`
	Text       string             `json:"text,omitempty"`
	Fields     []*AttachmentField `json:"fields,omitempty"`
	Footer     string             `json:"footer,omitempty"`
}

type AttachmentField struct {
	Title string `json:"title"`
	Value any    `json:"value"`
	Short bool   `json:"short"`
}

// UnmarshalJSON reads props leniently: Mattermost props are arbitrary JSON, so a field of an
// unexpected type is skipped instead of failing the post (and with it the whole post list).
func (p *PostProps) UnmarshalJSON(b []byte) error {
	*p = PostProps{}
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	json.Unmarshal(m["from_bot"], &p.FromBot)
	json.Unmarshal(m["from_webhook"], &p.FromWebhook)
	json.Unmarshal(m["override_username"], &p.OverrideUsername)
	var atts []map[string]json.RawMessage
	json.Unmarshal(m["attachments"], &atts)
	for _, a := range atts {
		s := func(k string) string {
			var v string
			json.Unmarshal(a[k], &v)
			return v
		}
		at := &Attachment{Fallback: s("fallback"), Color: s("color"), Pretext: s("pretext"),
			AuthorName: s("author_name"), Title: s("title"), TitleLink: s("title_link"), Text: s("text"), Footer: s("footer")}
		var fields []map[string]json.RawMessage
		json.Unmarshal(a["fields"], &fields)
		for _, f := range fields {
			af := &AttachmentField{}
			json.Unmarshal(f["title"], &af.Title)
			var v any
			if json.Unmarshal(f["value"], &v) == nil {
				switch v.(type) {
				case string, float64, bool:
					af.Value = v
				}
			}
			var short any
			json.Unmarshal(f["short"], &short)
			af.Short = short == true || short == "true"
			at.Fields = append(at.Fields, af)
		}
		p.Attachments = append(p.Attachments, at)
	}
	return nil
}

// PostMetadata has no embeds or external image data: the mirror makes browsers fetch nothing
// outside its own origin (link previews, permalink embeds and image embeds are all dropped).
type PostMetadata struct {
	Emojis    []*Emoji    `json:"emojis,omitempty"`
	Files     []*FileInfo `json:"files,omitempty"`
	Reactions []*Reaction `json:"reactions,omitempty"`
	Priority  *Priority   `json:"priority,omitempty"`
}

type Priority struct {
	Priority *string `json:"priority,omitempty"`
}

type Reaction struct {
	UserID    string `json:"user_id"`
	PostID    string `json:"post_id"`
	EmojiName string `json:"emoji_name"`
	CreateAt  int64  `json:"create_at"`
	UpdateAt  int64  `json:"update_at"`
	DeleteAt  int64  `json:"delete_at"`
	ChannelID string `json:"channel_id"`
}

type Emoji struct {
	ID        string `json:"id"`
	CreateAt  int64  `json:"create_at"`
	UpdateAt  int64  `json:"update_at"`
	DeleteAt  int64  `json:"delete_at"`
	CreatorID string `json:"creator_id"`
	Name      string `json:"name"`
}

type FileInfo struct {
	ID              string `json:"id"`
	PostID          string `json:"post_id"`
	ChannelID       string `json:"channel_id"`
	CreateAt        int64  `json:"create_at"`
	UpdateAt        int64  `json:"update_at"`
	DeleteAt        int64  `json:"delete_at"`
	Name            string `json:"name"`
	Extension       string `json:"extension"`
	Size            int64  `json:"size"`
	MimeType        string `json:"mime_type"`
	Width           int    `json:"width,omitempty"`
	Height          int    `json:"height,omitempty"`
	HasPreviewImage bool   `json:"has_preview_image,omitempty"`
	MiniPreview     []byte `json:"mini_preview,omitempty"`
}

// User is a handle plus avatar info: no names, contact data or timestamps.
type User struct {
	ID                string `json:"id"`
	Username          string `json:"username"`
	IsBot             bool   `json:"is_bot"`
	LastPictureUpdate int64  `json:"last_picture_update"`
}

// upTeam and upChannel are decoded from upstream for access checks; only Team and Channel
// (rendering fields) are ever served.
type upTeam struct {
	ID              string `json:"id"`
	DeleteAt        int64  `json:"delete_at"`
	DisplayName     string `json:"display_name"`
	Name            string `json:"name"`
	Type            string `json:"type"`
	AllowOpenInvite bool   `json:"allow_open_invite"`
	// Either means membership is managed by groups or an access policy: not a plain open team.
	GroupConstrained bool `json:"group_constrained"`
	PolicyEnforced   bool `json:"policy_enforced"`
	// Must be present and empty: any domain restriction means not every user can join.
	AllowedDomains *string `json:"allowed_domains"`
}

type Team struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Name        string `json:"name"`
	Type        string `json:"type"`
}

type upChannel struct {
	ID             string `json:"id"`
	DeleteAt       int64  `json:"delete_at"`
	TeamID         string `json:"team_id"`
	Type           string `json:"type"`
	DisplayName    string `json:"display_name"`
	Name           string `json:"name"`
	Header         string `json:"header"`
	Purpose        string `json:"purpose"`
	LastPostAt     int64  `json:"last_post_at"`
	LastRootPostAt int64  `json:"last_root_post_at"`
	// Either means membership is managed by groups or an access policy: not a plain open channel.
	GroupConstrained bool `json:"group_constrained"`
	PolicyEnforced   bool `json:"policy_enforced"`
}

type Channel struct {
	ID             string `json:"id"`
	TeamID         string `json:"team_id"`
	Type           string `json:"type"`
	DisplayName    string `json:"display_name"`
	Name           string `json:"name"`
	Header         string `json:"header"`
	Purpose        string `json:"purpose"`
	LastPostAt     int64  `json:"last_post_at"`
	LastRootPostAt int64  `json:"last_root_post_at"`
}

// PostList mirrors Mattermost's PostList shape.
type PostList struct {
	Order                     []string         `json:"order"`
	Posts                     map[string]*Post `json:"posts"`
	NextPostID                string           `json:"next_post_id"`
	PrevPostID                string           `json:"prev_post_id"`
	HasNext                   bool             `json:"has_next"`
	FirstInaccessiblePostTime int64            `json:"first_inaccessible_post_time"`
}

// refs collects the users and custom emoji a served post links to; only those may be fetched.
type refs struct {
	users  []string
	emojis []*Emoji
	names  []string // emoji names used in reactions
}

// sanitizePost returns nil when the post must not be shown at all.
func sanitizePost(p *Post, channelID string, r *refs) *Post {
	if p == nil || !validID(p.ID) || p.ChannelID != channelID || !allowedPostTypes[p.Type] {
		return nil
	}
	out := &Post{
		ID: p.ID, CreateAt: p.CreateAt, UpdateAt: p.UpdateAt, EditAt: p.EditAt, DeleteAt: p.DeleteAt,
		IsPinned: p.IsPinned, UserID: p.UserID, ChannelID: p.ChannelID, RootID: p.RootID,
		Type: p.Type, ReplyCount: p.ReplyCount, LastReplyAt: p.LastReplyAt, FileIDs: []string{},
	}
	if p.DeleteAt > 0 {
		// Tombstone: the id lets clients remove it; no content survives.
		out.Type = ""
		out.Metadata = &PostMetadata{}
		return out
	}
	out.Message = p.Message
	out.Hashtags = p.Hashtags
	out.EditAt = p.EditAt
	for _, id := range p.FileIDs {
		if validID(id) {
			out.FileIDs = append(out.FileIDs, id)
		}
	}
	out.Props = sanitizeProps(p.Props)
	if r != nil {
		r.users = append(r.users, p.UserID)
	}
	// Participants are not copied: a thread's participant list can name authors of hidden
	// replies. Thread responses add back only those proven by visible replies.
	out.Metadata = sanitizeMetadata(p.Metadata, p, r)
	return out
}

func sanitizeProps(p PostProps) PostProps {
	out := PostProps{FromBot: boolString(p.FromBot), FromWebhook: boolString(p.FromWebhook)}
	if out.FromWebhook == "true" || out.FromBot == "true" {
		out.OverrideUsername = p.OverrideUsername
	}
	for _, a := range p.Attachments {
		if a == nil {
			continue
		}
		c := *a
		c.TitleLink = safeLink(c.TitleLink)
		c.Fields = nil
		for _, f := range a.Fields {
			if f == nil {
				continue
			}
			switch f.Value.(type) {
			case string, float64, bool:
				c.Fields = append(c.Fields, &AttachmentField{Title: f.Title, Value: f.Value, Short: f.Short})
			}
		}
		out.Attachments = append(out.Attachments, &c)
	}
	return out
}

func boolString(s string) string {
	if s == "true" {
		return "true"
	}
	return ""
}

func safeLink(s string) string {
	l := strings.ToLower(s)
	if strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "http://") {
		return s
	}
	return ""
}

func sanitizeMetadata(m *PostMetadata, p *Post, r *refs) *PostMetadata {
	out := &PostMetadata{}
	if m == nil {
		return out
	}
	for _, e := range m.Emojis {
		if e != nil && validID(e.ID) && e.DeleteAt == 0 {
			se := &Emoji{ID: e.ID, CreateAt: e.CreateAt, UpdateAt: e.UpdateAt, Name: e.Name}
			out.Emojis = append(out.Emojis, se)
			if r != nil {
				r.emojis = append(r.emojis, se)
			}
		}
	}
	wanted := map[string]bool{}
	for _, id := range p.FileIDs {
		wanted[id] = true
	}
	for _, f := range m.Files {
		if sf := sanitizeFile(f, p.ID, p.ChannelID); sf != nil && wanted[sf.ID] {
			out.Files = append(out.Files, sf)
		}
	}
	for _, x := range m.Reactions {
		if sr := sanitizeReaction(x, p.ID, p.ChannelID); sr != nil {
			out.Reactions = append(out.Reactions, sr)
			if r != nil {
				r.users = append(r.users, sr.UserID)
				r.names = append(r.names, sr.EmojiName)
			}
		}
	}
	if m.Priority != nil && m.Priority.Priority != nil {
		pr := *m.Priority.Priority
		out.Priority = &Priority{Priority: &pr}
	}
	return out
}

var emojiNameRe = regexp.MustCompile(`^[a-zA-Z0-9_+\-]{1,64}$`)

func sanitizeReaction(x *Reaction, postID, channelID string) *Reaction {
	if x == nil || x.PostID != postID || !validID(x.UserID) || !emojiNameRe.MatchString(x.EmojiName) || x.DeleteAt != 0 {
		return nil
	}
	if x.ChannelID != "" && x.ChannelID != channelID {
		return nil
	}
	return &Reaction{UserID: x.UserID, PostID: x.PostID, EmojiName: x.EmojiName, CreateAt: x.CreateAt, UpdateAt: x.UpdateAt, ChannelID: channelID}
}

func sanitizeFile(f *FileInfo, postID, channelID string) *FileInfo {
	if f == nil || !validID(f.ID) || f.PostID != postID || f.DeleteAt != 0 {
		return nil
	}
	if f.ChannelID != "" && f.ChannelID != channelID {
		return nil
	}
	c := *f
	c.ChannelID = channelID
	return &c
}

func sanitizeUser(u *User) *User {
	if u == nil || !validID(u.ID) {
		return nil
	}
	c := *u
	return &c
}

func sanitizeTeam(t *upTeam) *Team {
	return &Team{ID: t.ID, DisplayName: t.DisplayName, Name: t.Name, Type: t.Type}
}

func sanitizeChannel(c *upChannel) *Channel {
	return &Channel{ID: c.ID, TeamID: c.TeamID, Type: c.Type, DisplayName: c.DisplayName, Name: c.Name,
		Header: c.Header, Purpose: c.Purpose, LastPostAt: c.LastPostAt, LastRootPostAt: c.LastRootPostAt}
}

// sameChannel compares everything but activity timestamps, which alone never republish a channel.
func sameChannel(a, b *Channel) bool {
	if a == nil || b == nil {
		return a == b
	}
	x, y := *a, *b
	x.LastPostAt, x.LastRootPostAt, y.LastPostAt, y.LastRootPostAt = 0, 0, 0, 0
	return x == y
}

func sanitizeEmoji(e *Emoji) *Emoji {
	if e == nil || !validID(e.ID) {
		return nil
	}
	return &Emoji{ID: e.ID, CreateAt: e.CreateAt, UpdateAt: e.UpdateAt, DeleteAt: e.DeleteAt, Name: e.Name}
}

// visibleParticipants keeps the root's participants who authored a visible reply in the list.
func visibleParticipants(upstream []*User, l *PostList) []*User {
	authors := map[string]bool{}
	for _, p := range l.Posts {
		if p.RootID != "" && p.DeleteAt == 0 {
			authors[p.UserID] = true
		}
	}
	var out []*User
	for _, u := range upstream {
		if su := sanitizeUser(u); su != nil && authors[su.ID] {
			out = append(out, su)
		}
	}
	return out
}

// sanitizePostList keeps only Town Square posts that may be shown, preserving order.
func sanitizePostList(l *PostList, channelID string, r *refs) *PostList {
	out := &PostList{Order: []string{}, Posts: map[string]*Post{}, HasNext: l.HasNext,
		FirstInaccessiblePostTime: l.FirstInaccessiblePostTime}
	for id, p := range l.Posts {
		if p != nil && p.ID == id {
			if sp := sanitizePost(p, channelID, r); sp != nil {
				out.Posts[id] = sp
			}
		}
	}
	for _, id := range l.Order {
		if out.Posts[id] != nil {
			out.Order = append(out.Order, id)
		}
	}
	// Cursors may name hidden posts; channel lists set them to visible ids (see channelPosts).
	return out
}

// clientConfigKeys is the allowlist of upstream client-config keys served to browsers.
// WebsocketURL/ports are never passed: browsers must use the mirror's own socket.
var clientConfigKeys = []string{
	"AboutLink", "AllowCustomThemes", "AndroidAppDownloadLink", "AppDownloadLink", "BuildDate",
	"BuildEnterpriseReady", "BuildHash", "BuildHashEnterprise", "BuildNumber", "CollapsedThreads",
	"CustomBrandText", "CustomDescriptionText", "DefaultClientLocale", "DefaultTheme",
	"EnableCustomBrand", "EnableCustomEmoji", "EnableFile", "EnableInlineLatex", "EnableLatex",
	"EnableThemeSelection", "ExperimentalViewArchivedChannels",
	"ExtendSessionLengthWithActivity", "HelpLink", "IosAppDownloadLink", "LockTeammateNameDisplay",
	"MaxFileSize", "MaxPostSize", "PrivacyPolicyLink", "ReportAProblemLink", "ShowFullName",
	"SiteName", "TeammateNameDisplay", "TermsOfServiceLink", "Version",
	"ThreadAutoFollow", "PostEditTimeLimit", "EnableEmojiPicker", "FileLevel",
}

// forcedConfig overrides values whose upstream setting would add write, account or plugin UI,
// or expose data the mirror does not serve.
var forcedConfig = map[string]string{
	"PluginsEnabled":              "false",
	"SiteURL":                     "", // the webapp then uses the mirror's own origin
	"EnableLinkPreviews":          "false",
	"EnableSVGs":                  "false",
	"EnablePermalinkPreviews":     "false",
	"ShowEmailAddress":            "false",
	"WebsocketURL":                "",
	"WebsocketPort":               "",
	"WebsocketSecurePort":         "",
	"EnableUserStatuses":          "false",
	"EnableUserTypingMessages":    "false",
	"EnableGifPicker":             "false",
	"EnableCommands":              "false",
	"EnableOnlyAdminIntegrations": "true",
	"DiagnosticsEnabled":          "false",
	"EnableDiagnostics":           "false",
	"EnableClientMetrics":         "false",
	"NoAccounts":                  "false",
	"EnableSignUpWithEmail":       "false",
	"EnableOpenServer":            "false",
	"EnableGuestAccounts":         "false",
	"FeatureFlagBurnOnRead":       "false",
	"FeatureFlagAutoTranslation":  "false",
	"FeatureFlagContentFlagging":  "false",
	"FeatureFlagChannelBookmarks": "false",
	"FeatureFlagEnableAIRecaps":   "false",
	"FeatureFlagAppsEnabled":      "false",
	"EnableTutorial":              "false", // no tours or onboarding for anonymous viewers
	"EnableOnboardingFlow":        "false",
}

func sanitizeClientConfig(up map[string]string) map[string]string {
	out := map[string]string{}
	for _, k := range clientConfigKeys {
		if v, ok := up[k]; ok {
			out[k] = v
		}
	}
	if v := up["EnableMobileFileDownload"]; v == "true" || v == "false" {
		out["EnableMobileFileDownload"] = v
	}
	for k, v := range forcedConfig {
		out[k] = v
	}
	return out
}

var licenseKeys = []string{"IsLicensed", "SkuShortName", "Cluster", "Company"}

func sanitizeLicense(up map[string]string) map[string]string {
	out := map[string]string{}
	for _, k := range licenseKeys {
		if v, ok := up[k]; ok {
			out[k] = v
		}
	}
	return out
}

// mustJSON marshals DTOs that are known to be encodable.
func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
