package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
)

type fixture struct {
	team            *model.Team
	channels        map[string]*model.Channel
	posts           map[string]*model.Post
	order           []string
	file            *model.FileInfo
	fileReads       int
	closeDuringRead bool
	lastPage        int
}

func (f *fixture) GetTeamByName(string) (*model.Team, *model.AppError)    { return f.team, nil }
func (f *fixture) GetChannel(id string) (*model.Channel, *model.AppError) { return f.channels[id], nil }
func (f *fixture) GetPublicChannelsForTeam(string, int, int) ([]*model.Channel, *model.AppError) {
	var result []*model.Channel
	for _, c := range f.channels {
		result = append(result, c)
	}
	return result, nil
}
func (f *fixture) GetPostsForChannel(_ string, page, _ int) (*model.PostList, *model.AppError) {
	f.lastPage = page
	return &model.PostList{Order: f.order, Posts: f.posts}, nil
}
func (f *fixture) GetPostThread(string) (*model.PostList, *model.AppError) {
	return &model.PostList{Order: f.order, Posts: f.posts}, nil
}
func (f *fixture) GetPost(id string) (*model.Post, *model.AppError) { return f.posts[id], nil }
func (f *fixture) GetUser(string) (*model.User, *model.AppError) {
	return &model.User{Username: "publicuser", Nickname: "Public Name", Email: "email-hidden@example.test"}, nil
}
func (f *fixture) GetFileInfo(string) (*model.FileInfo, *model.AppError) { return f.file, nil }
func (f *fixture) GetFile(string) ([]byte, *model.AppError) {
	f.fileReads++
	if f.closeDuringRead {
		f.channels[f.file.ChannelId].Type = model.ChannelTypePrivate
	}
	return []byte("public bytes"), nil
}

func TestPublicReader(t *testing.T) {
	teamID, publicID, privateID, archivedID, restrictedID := model.NewId(), model.NewId(), model.NewId(), model.NewId(), model.NewId()
	root, reply, deleted, private, protected, fileID := model.NewId(), model.NewId(), model.NewId(), model.NewId(), model.NewId(), model.NewId()
	f := &fixture{
		team: &model.Team{Id: teamID, Name: "osai", Type: model.TeamOpen, AllowOpenInvite: true},
		channels: map[string]*model.Channel{
			publicID:     {Id: publicID, TeamId: teamID, Type: model.ChannelTypeOpen, DisplayName: "Public discussion"},
			privateID:    {Id: privateID, TeamId: teamID, Type: model.ChannelTypePrivate, DisplayName: "Private label"},
			archivedID:   {Id: archivedID, TeamId: teamID, Type: model.ChannelTypeOpen, DisplayName: "Archived label", DeleteAt: 1},
			restrictedID: {Id: restrictedID, TeamId: teamID, Type: model.ChannelTypeOpen, DisplayName: "Restricted label", PolicyEnforced: true},
		},
		posts: map[string]*model.Post{
			root:      {Id: root, ChannelId: publicID, Message: "Updated **public body** <script>alert(1)</script>", EditAt: 1, FileIds: []string{fileID}},
			reply:     {Id: reply, ChannelId: publicID, RootId: root, Message: "Visible reply"},
			deleted:   {Id: deleted, ChannelId: publicID, RootId: root, Message: "Deleted body", DeleteAt: 1},
			private:   {Id: private, ChannelId: privateID, RootId: root, Message: "Private body", FileIds: []string{fileID}},
			protected: {Id: protected, ChannelId: publicID, RootId: root, Message: "Protected body", Type: model.PostTypeBurnOnRead},
		},
		order: []string{root, reply, deleted, private, protected},
		file:  &model.FileInfo{Id: fileID, PostId: root, ChannelId: publicID, Name: "example.pdf", Size: 12},
	}
	channel := "/channel/" + publicID
	file := channel + "/post/" + root + "/file/" + fileID
	cases := []struct {
		name, method, path string
		code               int
		contains, excludes []string
	}{
		{"list", http.MethodGet, "/", 200, []string{"Public discussion"}, []string{"Private label", "Archived label", "Restricted label"}},
		{"channel", http.MethodGet, channel + "?page=2", 200, []string{"<strong>public body</strong>", "Public Name", "Edited", "Visible reply", "example.pdf", "%3Fpage%3D2"}, []string{"Deleted body", "Private body", "Protected body", "<script>", "email-hidden@example.test"}},
		{"thread", http.MethodGet, channel + "/thread/" + root, 200, []string{"Visible reply"}, []string{"Deleted body", "Private body", "Protected body"}},
		{"private", http.MethodGet, "/channel/" + privateID, 404, nil, nil},
		{"archived", http.MethodGet, "/channel/" + archivedID, 404, nil, nil},
		{"restricted", http.MethodGet, "/channel/" + restrictedID, 404, nil, nil},
		{"deleted thread", http.MethodGet, channel + "/thread/" + deleted, 404, nil, nil},
		{"forged attachment parent", http.MethodGet, channel + "/post/" + private + "/file/" + fileID, 404, nil, nil},
		{"attachment", http.MethodGet, file, 200, []string{"public bytes"}, nil},
		{"head attachment", http.MethodHead, file, 200, nil, []string{"public bytes"}},
		{"write", http.MethodPost, channel, 405, nil, nil},
	}
	slots := make(chan struct{}, 2)
	published := &settings{TeamName: "osai"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			serve(f, published, slots, false, w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.code {
				t.Fatalf("status %d, want %d", w.Code, tc.code)
			}
			body := w.Body.String()
			for _, text := range tc.contains {
				if !strings.Contains(body, text) {
					t.Errorf("missing %q", text)
				}
			}
			for _, text := range tc.excludes {
				if strings.Contains(body, text) {
					t.Errorf("exposed %q", text)
				}
			}
			if tc.name == "channel" && f.lastPage != 2 {
				t.Error("wrong datastore page")
			}
			if tc.path == file && w.Header().Get("Content-Disposition") != "attachment; filename=example.pdf" {
				t.Error("missing attachment disposition")
			}
		})
	}
	if f.fileReads != 1 {
		t.Fatalf("expected one file body read, got %d", f.fileReads)
	}
	signedIn := httptest.NewRecorder()
	serve(f, published, slots, true, signedIn, httptest.NewRequest(http.MethodGet, channel+"/thread/"+root, nil))
	if !strings.Contains(signedIn.Body.String(), "href=\"/osai/pl/"+root+"\">Open in chat") ||
		strings.Contains(signedIn.Body.String(), "/sso/signin") {
		t.Error("signed-in reader did not link to the native thread")
	}
	four := httptest.NewRecorder()
	serve(f, &settings{TeamName: "osai", RocketOrigin: "https://rocket.example"}, slots, false, four, httptest.NewRequest(http.MethodGet, "/", nil))
	if b := four.Body.String(); !strings.Contains(b, ">Mattermost</a>") || !strings.Contains(b, `href="https://rocket.example/">Rocket.Chat`) {
		t.Error("four-site nav missing")
	}
	f.closeDuringRead = true
	w := httptest.NewRecorder()
	serve(f, published, slots, false, w, httptest.NewRequest(http.MethodGet, file, nil))
	if w.Code != 404 || strings.Contains(w.Body.String(), "public bytes") {
		t.Fatalf("file escaped after channel became private: HTTP %d", w.Code)
	}
}
