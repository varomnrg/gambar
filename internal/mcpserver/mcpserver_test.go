package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/varomnrg/gambar/internal/config"
	"github.com/varomnrg/gambar/internal/core"
	"github.com/varomnrg/gambar/internal/store"
)

type bearer struct {
	tok  string
	base http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.tok)
	return b.base.RoundTrip(r)
}

type fixture struct {
	app *core.App
	srv *httptest.Server
}

func setup(t *testing.T) *fixture {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	app := &core.App{Cfg: config.Config{MaxImageBytes: 15 << 20, CodeLetters: 6, PublicBaseURL: "https://img.example", PrivateBaseURL: "http://dash.example"},
		St: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	srv := httptest.NewServer(Handler(app, nil))
	t.Cleanup(srv.Close)
	return &fixture{app: app, srv: srv}
}

func (f *fixture) client(t *testing.T, name string) *mcp.ClientSession {
	cs, _ := f.clientID(t, name)
	return cs
}

func (f *fixture) clientID(t *testing.T, name string) (*mcp.ClientSession, int64) {
	t.Helper()
	tk, tok, err := f.app.St.CreateToken(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return f.connect(t, tok), tk.ID
}

func (f *fixture) connect(t *testing.T, tok string) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: f.srv.URL,
		HTTPClient: &http.Client{Transport: bearer{tok, http.DefaultTransport}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func call[T any](t *testing.T, cs *mcp.ClientSession, name string, args any) (T, *mcp.CallToolResult) {
	t.Helper()
	var out T
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.IsError {
		return out, res
	}
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out, res
}

func errText(res *mcp.CallToolResult) string {
	if res == nil || !res.IsError || len(res.Content) == 0 {
		return ""
	}
	if tc, ok := res.Content[0].(*mcp.TextContent); ok {
		return tc.Text
	}
	return "error"
}

func bigPNG(t *testing.T, w, h int) string {
	im := image.NewGray(image.Rect(0, 0, w, h))
	for i := range im.Pix {
		im.Pix[i] = byte(i)
	}
	var b bytes.Buffer
	png.Encode(&b, im)
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func TestInstructionsAndTools(t *testing.T) {
	f := setup(t)
	cs := f.client(t, "pi")
	init := cs.InitializeResult()
	if init == nil || !strings.Contains(init.Instructions, "create_upload_session") || !strings.Contains(init.Instructions, "temporary") {
		t.Fatal("server instructions missing routing")
	}
	if len(Instructions) > 2000 {
		t.Errorf("instructions %d chars", len(Instructions))
	}
	head := Instructions
	if len(head) > 512 {
		head = head[:512]
	}
	for _, w := range []string{"upload_image", "create_upload_session", "curl", "public", "temporary"} {
		if !strings.Contains(head, w) {
			t.Errorf("first 512 characters lack %q", w)
		}
	}
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	sort.Strings(names)
	want := []string{"create_album", "create_upload_session", "delete_album", "delete_image", "delete_smart_album", "get_image",
		"list_albums", "list_images", "rename_album", "restore_image", "save_smart_album", "trash_image", "update_image", "upload_image"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("tools %v", names)
	}
}

func TestBadToken(t *testing.T) {
	f := setup(t)
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	_, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: f.srv.URL,
		HTTPClient: &http.Client{Transport: bearer{"wrong", http.DefaultTransport}}}, nil)
	if err == nil {
		t.Fatal("connected with a wrong token")
	}
}

func TestToolsEndToEnd(t *testing.T) {
	f := setup(t)
	cs := f.client(t, "pi")
	up, res := call[ImageInfo](t, cs, "upload_image", map[string]any{"data": bigPNG(t, 2400, 1200), "filename": "net-map.png",
		"tags": []string{"Infra"}, "album": "Docs", "description": "network map"})
	if res.IsError {
		t.Fatal(errText(res))
	}
	if up.URL != "https://img.example/"+up.Code+".png" || up.Uploader != "pi" || up.Title != "net-map" || up.Album != "Docs" || !up.Public || up.Status != "public" {
		t.Fatalf("upload: %+v", up)
	}
	if _, res := call[ImageInfo](t, cs, "upload_image", map[string]any{"data": base64.StdEncoding.EncodeToString([]byte("<svg/>"))}); !strings.Contains(errText(res), "unsupported") {
		t.Errorf("svg: %q", errText(res))
	}

	got, res := call[getOut](t, cs, "get_image", map[string]any{"code": up.Code, "preview": true})
	if res.IsError || got.Image.Code != up.Code {
		t.Fatal(errText(res))
	}
	var preview *mcp.ImageContent
	for _, c := range res.Content {
		if ic, ok := c.(*mcp.ImageContent); ok {
			preview = ic
		}
	}
	if preview == nil || preview.MIMEType != "image/jpeg" {
		t.Fatal("no JPEG preview")
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(preview.Data))
	if err != nil || cfg.Width != 1600 || cfg.Height != 800 {
		t.Errorf("preview %dx%d %v", cfg.Width, cfg.Height, err)
	}

	pub := false
	upd, res := call[ImageInfo](t, cs, "update_image", map[string]any{"code": up.Code, "public": pub, "add_tags": []string{"map"}, "starred": true})
	if res.IsError || upd.Public || !upd.Starred || len(upd.Tags) != 2 {
		t.Fatalf("update: %+v %s", upd, errText(res))
	}
	l, _ := call[listOut](t, cs, "list_images", map[string]any{"query": "network"})
	if l.Total != 1 || l.Images[0].Code != up.Code {
		t.Fatalf("search: %+v", l)
	}
	l, _ = call[listOut](t, cs, "list_images", map[string]any{"visibility": "public"})
	if l.Total != 0 {
		t.Fatal("private image listed as public")
	}

	sa, res := call[smartOut](t, cs, "save_smart_album", map[string]any{"name": "Maps", "rule": map[string]any{"all": []map[string]string{{"field": "tag", "op": "is", "value": "map"}}}})
	if res.IsError || sa.ID == 0 {
		t.Fatal(errText(res))
	}
	if _, res := call[smartOut](t, cs, "save_smart_album", map[string]any{"name": "Bad", "rule": map[string]any{"all": []map[string]string{{"field": "colour", "op": "is", "value": "red"}}}}); !res.IsError {
		t.Error("bad rule saved")
	}
	l, _ = call[listOut](t, cs, "list_images", map[string]any{"smart_album": "Maps"})
	if l.Total != 1 {
		t.Fatal("smart album")
	}
	al, _ := call[albumsOut](t, cs, "list_albums", map[string]any{})
	if len(al.Albums) != 1 || al.Albums[0].Count != 1 || len(al.SmartAlbums) != 1 {
		t.Fatalf("albums: %+v", al)
	}
	if _, res := call[albumOut](t, cs, "rename_album", map[string]any{"name": "Docs", "new_name": "Diagrams"}); res.IsError {
		t.Fatal(errText(res))
	}
	if _, res := call[albumOut](t, cs, "create_album", map[string]any{"name": "Spare"}); res.IsError {
		t.Fatal(errText(res))
	}
	if _, res := call[countOut](t, cs, "delete_album", map[string]any{"name": "Spare"}); res.IsError {
		t.Fatal(errText(res))
	}
	if _, res := call[countOut](t, cs, "delete_smart_album", map[string]any{"name": "Maps"}); res.IsError {
		t.Fatal(errText(res))
	}

	tr, _ := call[countOut](t, cs, "trash_image", map[string]any{"codes": []string{up.Code}})
	if tr.Done != 1 {
		t.Fatal("trash")
	}
	l, _ = call[listOut](t, cs, "list_images", map[string]any{"trashed": true})
	if l.Total != 1 || l.Images[0].Status != "trashed" {
		t.Fatal("trash list")
	}
	if rs, _ := call[countOut](t, cs, "restore_image", map[string]any{"codes": []string{up.Code}}); rs.Done != 1 {
		t.Fatal("restore")
	}
	del, _ := call[countOut](t, cs, "delete_image", map[string]any{"codes": []string{up.Code}})
	if del.Done != 0 || len(del.Refused) != 1 {
		t.Fatalf("non-temporary image deleted: %+v", del)
	}

	se, res := call[sessionOut](t, cs, "create_upload_session", map[string]any{"max_files": 5, "temporary": true, "tags": []string{"e2e"}})
	if res.IsError || !strings.HasPrefix(se.UploadURL, "https://img.example/u/") || !strings.Contains(se.Example, se.UploadURL) {
		t.Fatalf("session: %+v %s", se, errText(res))
	}
	if _, res := call[sessionOut](t, cs, "create_upload_session", map[string]any{"max_files": 501}); !res.IsError {
		t.Error("max_files 501 accepted")
	}
}

// LAB-91-P5 (tool side): delete_image refuses non-temporary images and other tokens' sessions.
func TestDeleteImageScope(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	a, ta := f.clientID(t, "agent-a")
	b, tb := f.clientID(t, "agent-b")
	mk := func(tok int64, temporary bool) string {
		se, _, _ := f.app.St.CreateSession(ctx, tok, 5, store.SessionDefaults{Public: true}, temporary)
		data, _ := base64.StdEncoding.DecodeString(bigPNG(t, 4, 4))
		im, err := f.app.Upload(ctx, bytes.NewReader(data), core.UploadOpts{Public: true, TokenID: tok, SessionID: se.ID, Temporary: temporary})
		if err != nil {
			t.Fatal(err)
		}
		return im.Code
	}
	mine, kept, theirs := mk(ta, true), mk(ta, false), mk(tb, true)
	out, _ := call[countOut](t, a, "delete_image", map[string]any{"codes": []string{mine, kept, theirs}})
	sort.Strings(out.Refused)
	want := []string{kept, theirs}
	sort.Strings(want)
	if out.Done != 1 || strings.Join(out.Refused, ",") != strings.Join(want, ",") {
		t.Fatalf("a: %+v", out)
	}
	if _, err := f.app.St.Get(ctx, mine); err != store.ErrNotFound {
		t.Error("own temporary image survived")
	}
	if out, _ := call[countOut](t, b, "delete_image", map[string]any{"codes": []string{theirs}}); out.Done != 1 {
		t.Error("b could not delete its own temporary image")
	}
}
