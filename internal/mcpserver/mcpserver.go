// Package mcpserver is gambar's MCP server for agents, admitted by named agent tokens.
package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/varomnrg/gambar/internal/core"
	"github.com/varomnrg/gambar/internal/media"
	"github.com/varomnrg/gambar/internal/store"
)

// Instructions guide agents across tools (D29). The first 512 characters carry the routing rule.
const Instructions = `gambar hosts images and returns links. ROUTING: for one or two small images, call upload_image with base64 data. For more than 3 files, or any file over 2 MB, call create_upload_session once and send the files with curl (file bytes never pass through your context): curl -sS -F file=@a.png -F file=@b.png <upload_url>; run up to 8 such requests in parallel; each response lists the links in file order.

PRIVACY: new images are public by link by default. Pass public:false, or ask the user first, for anything that could be sensitive (credentials, personal data, private chats). Never paste an image's private details (camera, GPS location, OCR text) into public places.

TEST RUNS: create the session with temporary:true and an album or tag naming the run; when done, delete those images with delete_image. Agents can permanently delete only their own temporary session uploads; anything else goes to the Trash with trash_image, and only the user empties the Trash.

FINDING: list_images searches titles, descriptions, tags and the text inside images. get_image with preview:true lets you see an image. Organise with tags (free labels), one folder album per image, and smart albums (saved rules).

Links look like <base>/<code>.<ext>. Expiry makes an image private (it is kept); it never deletes.`

// Server builds the MCP server and its HTTP handler.
type Server struct {
	app *core.App
}

func tokenFrom(ctx context.Context, req *mcp.CallToolRequest) int64 {
	if req != nil && req.Extra != nil && req.Extra.TokenInfo != nil {
		if id, ok := req.Extra.TokenInfo.Extra["token_id"].(int64); ok {
			return id
		}
	}
	return 0
}

// Handler serves MCP for any live agent token.
func Handler(app *core.App, limiter func(r *http.Request) bool) http.Handler {
	s := &Server{app: app}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.server() }, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		DisableLocalhostProtection: true, // the bearer token is the boundary; gambar sits behind a proxy
		MaxRequestBodyBytes:        app.Cfg.MaxImageBytes*4/3 + 1<<20,
	})
	verify := func(ctx context.Context, got string, r *http.Request) (*auth.TokenInfo, error) {
		t, err := app.St.Authenticate(ctx, got)
		if err != nil {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{UserID: strconv.FormatInt(t.ID, 10), Expiration: time.Now().Add(time.Hour),
			Extra: map[string]any{"token_id": t.ID, "name": t.Name}}, nil
	}
	guarded := auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{})(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if limiter != nil && !limiter(r) {
			http.Error(w, "slow_down", http.StatusTooManyRequests)
			return
		}
		guarded.ServeHTTP(w, r)
	})
}

// --- tool inputs and outputs ---

type uploadIn struct {
	Data        string   `json:"data" jsonschema:"The image file, base64-encoded (PNG, JPEG, WebP, GIF or AVIF, at most 15 MB). For more than 3 files or anything over 2 MB use create_upload_session instead."`
	Filename    string   `json:"filename,omitempty" jsonschema:"Original file name, used as the title when no title is given"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty" jsonschema:"One line saying what the image shows; it is searchable"`
	Tags        []string `json:"tags,omitempty"`
	Album       string   `json:"album,omitempty" jsonschema:"Folder album name; created if missing"`
	Public      *bool    `json:"public,omitempty" jsonschema:"Default true (anyone with the link). false keeps it private to the user"`
	Expires     string   `json:"expires,omitempty" jsonschema:"never (default), a number of days such as 1, 7 or 30, or a date YYYY-MM-DD; expiry makes the image private, it is not deleted"`
}

// ImageInfo is what tools return about an image.
type ImageInfo struct {
	Code         string   `json:"code"`
	URL          string   `json:"url" jsonschema:"Public link (works only while public, not trashed and not expired)"`
	DashboardURL string   `json:"dashboard_url"`
	ThumbURL     string   `json:"thumbnail_url,omitempty"`
	Type         string   `json:"type"`
	Bytes        int64    `json:"bytes"`
	Width        int      `json:"width,omitempty"`
	Height       int      `json:"height,omitempty"`
	Title        string   `json:"title,omitempty"`
	Description  string   `json:"description,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	Album        string   `json:"album,omitempty"`
	Public       bool     `json:"public"`
	Status       string   `json:"status" jsonschema:"public, private, expired or trashed"`
	Starred      bool     `json:"starred,omitempty"`
	ExpiresAt    string   `json:"expires_at,omitempty"`
	Uploader     string   `json:"uploader" jsonschema:"agent token name, or 'Timothy' for dashboard uploads"`
	Temporary    bool     `json:"temporary,omitempty"`
	CreatedAt    string   `json:"created_at"`
}

func (s *Server) info(im store.Image) ImageInfo {
	now := s.app.St.Now()
	status := "public"
	switch {
	case im.Trashed():
		status = "trashed"
	case im.Expired(now):
		status = "expired"
	case !im.Public:
		status = "private"
	}
	up := im.Uploader
	if im.TokenID == 0 {
		up = "Timothy"
	}
	out := ImageInfo{Code: im.Code, URL: s.app.PublicURL(im), DashboardURL: s.app.PrivateURL(im), Type: im.Ext, Bytes: im.Bytes,
		Width: im.Width, Height: im.Height, Title: im.Title, Description: im.Description, Tags: im.Tags, Album: im.AlbumName,
		Public: im.Public, Status: status, Starred: im.Starred, Uploader: up, Temporary: im.Temporary,
		CreatedAt: im.CreatedAt.Format(time.RFC3339)}
	if im.ThumbState == "done" {
		out.ThumbURL = s.app.ThumbURL(im)
	}
	if !im.ExpiresAt.IsZero() {
		out.ExpiresAt = im.ExpiresAt.Format(time.RFC3339)
	}
	return out
}

type sessionIn struct {
	MaxFiles    int      `json:"max_files" jsonschema:"How many files you will send, 1 to 500"`
	Title       string   `json:"title,omitempty" jsonschema:"Default title; empty uses each file name"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Album       string   `json:"album,omitempty" jsonschema:"Folder album for every file; created if missing"`
	Public      *bool    `json:"public,omitempty" jsonschema:"Default true"`
	Expires     string   `json:"expires,omitempty"`
	Temporary   bool     `json:"temporary,omitempty" jsonschema:"Mark the uploads as temporary (for example a test run) so you may permanently delete them later with delete_image"`
}

type sessionOut struct {
	UploadURL string `json:"upload_url"`
	ExpiresAt string `json:"expires_at"`
	MaxFiles  int    `json:"max_files"`
	Example   string `json:"curl_example"`
	Response  string `json:"response_format"`
}

type listIn struct {
	Query      string `json:"query,omitempty" jsonschema:"Words to find in titles, descriptions, tags and text inside images; an exact code also matches"`
	Album      string `json:"album,omitempty"`
	SmartAlbum string `json:"smart_album,omitempty"`
	Tag        string `json:"tag,omitempty"`
	Visibility string `json:"visibility,omitempty" jsonschema:"public, private, expired or expiring"`
	Trashed    bool   `json:"trashed,omitempty" jsonschema:"true lists the Trash instead"`
	Starred    bool   `json:"starred,omitempty"`
	Uploader   string `json:"uploader,omitempty" jsonschema:"An agent token name, or 'me' for the user's own uploads"`
	Type       string `json:"type,omitempty" jsonschema:"png, jpg, webp, gif or avif"`
	Limit      int    `json:"limit,omitempty" jsonschema:"Default 50, at most 200"`
	Offset     int    `json:"offset,omitempty"`
}

type listOut struct {
	Total  int         `json:"total"`
	Images []ImageInfo `json:"images"`
}

type getIn struct {
	Code    string `json:"code"`
	Preview bool   `json:"preview,omitempty" jsonschema:"Also return the image itself (longest side up to 1600 px) so you can see it"`
}

type privateDetails struct {
	Camera           string      `json:"camera,omitempty"`
	Lens             string      `json:"lens,omitempty"`
	TakenAt          string      `json:"taken_at,omitempty"`
	GPS              *[2]float64 `json:"gps,omitempty" jsonschema:"latitude, longitude; private, never share"`
	Orientation      int         `json:"orientation,omitempty"`
	HadMetadataBytes int64       `json:"original_metadata_bytes"`
	OCRText          string      `json:"ocr_text,omitempty" jsonschema:"Text read from the image; private"`
	OCRState         string      `json:"ocr_state"`
}

type getOut struct {
	Image     ImageInfo      `json:"image"`
	Private   privateDetails `json:"private"`
	Views7    int            `json:"views_7d"`
	Views30   int            `json:"views_30d"`
	Uniques30 int            `json:"unique_visitors_30d"`
	Referrers []string       `json:"referrers,omitempty"`
}

type updateIn struct {
	Code        string    `json:"code"`
	Title       *string   `json:"title,omitempty"`
	Description *string   `json:"description,omitempty"`
	Tags        *[]string `json:"tags,omitempty" jsonschema:"Replace all tags"`
	AddTags     []string  `json:"add_tags,omitempty"`
	RemoveTags  []string  `json:"remove_tags,omitempty"`
	Album       *string   `json:"album,omitempty" jsonschema:"Folder album name (created if missing); empty string removes it from its album"`
	Public      *bool     `json:"public,omitempty"`
	Expires     *string   `json:"expires,omitempty" jsonschema:"never, a number of days, or YYYY-MM-DD"`
	Starred     *bool     `json:"starred,omitempty"`
}

type codesIn struct {
	Codes []string `json:"codes"`
}

type countOut struct {
	Done    int      `json:"done"`
	Refused []string `json:"refused,omitempty" jsonschema:"Codes you may not permanently delete (only your own temporary session uploads); use trash_image for those"`
}

type albumOut struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type albumsOut struct {
	Albums      []albumOut `json:"albums"`
	SmartAlbums []smartOut `json:"smart_albums"`
}

type smartOut struct {
	ID   int64      `json:"id"`
	Name string     `json:"name"`
	Rule store.Rule `json:"rule"`
}

type nameIn struct {
	Name string `json:"name"`
}

type renameIn struct {
	Name    string `json:"name"`
	NewName string `json:"new_name"`
}

type smartIn struct {
	Name string     `json:"name"`
	Rule store.Rule `json:"rule" jsonschema:"{\"all\":[{\"field\":...,\"op\":...,\"value\":...}]}; every condition must hold"`
}

func (s *Server) albumID(ctx context.Context, name string) (int64, error) {
	if strings.TrimSpace(name) == "" {
		return 0, nil
	}
	a, err := s.app.St.EnsureAlbum(ctx, name)
	return a.ID, err
}

func boolOr(b *bool, d bool) bool {
	if b == nil {
		return d
	}
	return *b
}

func userErr(err error) error {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return errors.New("not found")
	case errors.Is(err, store.ErrInvalid), errors.Is(err, store.ErrConflict), errors.Is(err, media.ErrUnsupported),
		errors.Is(err, media.ErrTooLarge), errors.Is(err, media.ErrEmpty):
		return err
	}
	return err
}

func ruleHelp() string {
	var parts []string
	for f, ops := range store.RuleFields {
		parts = append(parts, f+" ("+strings.Join(ops, "/")+")")
	}
	return strings.Join(parts, ", ")
}

func (s *Server) server() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "gambar", Version: core.Version}, &mcp.ServerOptions{Instructions: Instructions})
	st := s.app.St

	mcp.AddTool(srv, &mcp.Tool{Name: "upload_image", Description: "Upload one image (base64) and get its link. For more than 3 files or any file over 2 MB, use create_upload_session. New images are public by link unless public is false."},
		func(ctx context.Context, req *mcp.CallToolRequest, in uploadIn) (*mcp.CallToolResult, ImageInfo, error) {
			data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.Data))
			if err != nil {
				return nil, ImageInfo{}, errors.New("data is not valid base64")
			}
			exp, err := core.ParseExpiry(in.Expires, st.Now())
			if err != nil {
				return nil, ImageInfo{}, err
			}
			alb, err := s.albumID(ctx, in.Album)
			if err != nil {
				return nil, ImageInfo{}, userErr(err)
			}
			title := in.Title
			if title == "" {
				title = baseName(in.Filename)
			}
			im, err := s.app.Upload(ctx, bytes.NewReader(data), core.UploadOpts{Title: title, Description: in.Description, Tags: in.Tags,
				AlbumID: alb, Public: boolOr(in.Public, true), ExpiresAt: exp, TokenID: tokenFrom(ctx, req)})
			if err != nil {
				return nil, ImageInfo{}, userErr(err)
			}
			return nil, s.info(im), nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "create_upload_session", Description: "Open an upload session for many or large files (valid 10 minutes). Then send files with curl as multipart 'file' parts, several per request and/or in parallel; each response lists the links in order. Album, tags, expiry and visibility apply to every file. Set temporary for test runs so you can delete them afterwards."},
		func(ctx context.Context, req *mcp.CallToolRequest, in sessionIn) (*mcp.CallToolResult, sessionOut, error) {
			exp, err := core.ParseExpiry(in.Expires, st.Now())
			if err != nil {
				return nil, sessionOut{}, err
			}
			alb, err := s.albumID(ctx, in.Album)
			if err != nil {
				return nil, sessionOut{}, userErr(err)
			}
			if in.MaxFiles < 1 || in.MaxFiles > store.MaxSessionFiles {
				return nil, sessionOut{}, fmt.Errorf("max_files must be 1 to %d", store.MaxSessionFiles)
			}
			d := store.SessionDefaults{Title: in.Title, Description: in.Description, Tags: in.Tags, AlbumID: alb, Public: boolOr(in.Public, true)}
			if !exp.IsZero() {
				d.ExpiresAt = exp.Unix()
			}
			se, secret, err := st.CreateSession(ctx, tokenFrom(ctx, req), in.MaxFiles, d, in.Temporary)
			if err != nil {
				return nil, sessionOut{}, err
			}
			u := s.app.UploadURL(secret)
			return nil, sessionOut{UploadURL: u, ExpiresAt: se.ExpiresAt.Format(time.RFC3339), MaxFiles: se.MaxFiles,
				Example:  "curl -sS -F file=@shot1.png -F file=@shot2.png " + u,
				Response: `{"images":[{"name":"shot1.png","code":"…","url":"…"},{"name":"shot2.png","error":"too_large"}]}`}, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "list_images", Description: "Find images: search words (titles, descriptions, tags, text inside images), filter by album, smart album, tag, visibility, uploader, type, starred, or list the Trash. Newest first, starred on top."},
		func(ctx context.Context, req *mcp.CallToolRequest, in listIn) (*mcp.CallToolResult, listOut, error) {
			f := store.Filter{Query: in.Query, Tag: in.Tag, Visibility: in.Visibility, Trashed: in.Trashed, Starred: in.Starred,
				Uploader: in.Uploader, Type: in.Type, Limit: in.Limit, Offset: in.Offset}
			if f.Limit <= 0 {
				f.Limit = 50
			}
			if f.Limit > 200 {
				f.Limit = 200
			}
			if in.Album != "" {
				a, err := st.AlbumByName(ctx, in.Album)
				if err != nil {
					return nil, listOut{}, fmt.Errorf("no album %q", in.Album)
				}
				f.AlbumID = a.ID
			}
			if in.SmartAlbum != "" {
				a, err := st.SmartAlbum(ctx, 0, in.SmartAlbum)
				if err != nil {
					return nil, listOut{}, fmt.Errorf("no smart album %q", in.SmartAlbum)
				}
				f.SmartAlbum = &a.Rule
			}
			list, total, err := st.List(ctx, f)
			if err != nil {
				return nil, listOut{}, userErr(err)
			}
			out := listOut{Total: total, Images: []ImageInfo{}}
			for _, im := range list {
				out.Images = append(out.Images, s.info(im))
			}
			return nil, out, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "get_image", Description: "One image's details, its private photo details and text read from it, and view counts. preview:true also returns the image so you can see it."},
		func(ctx context.Context, req *mcp.CallToolRequest, in getIn) (*mcp.CallToolResult, getOut, error) {
			im, err := st.Get(ctx, strings.TrimSpace(in.Code))
			if err != nil {
				return nil, getOut{}, userErr(err)
			}
			out := getOut{Image: s.info(im), Private: privateDetails{Lens: im.Lens, Orientation: im.Orientation,
				HadMetadataBytes: im.MetaBytes, OCRText: im.OCRText, OCRState: im.OCRState}}
			out.Private.Camera = strings.TrimSpace(im.CameraMake + " " + im.CameraModel)
			if !im.TakenAt.IsZero() {
				out.Private.TakenAt = im.TakenAt.Format("2006-01-02 15:04:05")
			}
			if im.GPS {
				out.Private.GPS = &[2]float64{im.GPSLat, im.GPSLon}
			}
			if s.app.Stats != nil {
				if sum, err := s.app.Stats.For(ctx, im.Code); err == nil {
					out.Views7, out.Views30, out.Uniques30 = sum.Views7, sum.Views30, sum.Uniques30
					for _, r := range sum.Referrers {
						out.Referrers = append(out.Referrers, fmt.Sprintf("%v (%v)", r[0], r[1]))
					}
				}
			}
			if !in.Preview {
				return nil, out, nil
			}
			if im.Ext == "avif" {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "AVIF previews are not available; open the dashboard link."}}}, out, nil
			}
			m, err := media.Scaled(st.ImagePath(im.Code, im.Ext), im.Orientation, 1600, false)
			if err != nil {
				return nil, out, nil
			}
			var buf bytes.Buffer
			if err := media.WriteJPEG(&buf, m, 80); err != nil {
				return nil, out, nil
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: buf.Bytes(), MIMEType: "image/jpeg"}}}, out, nil
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "update_image", Description: "Change an image: title, description, tags, folder album, public/private, expiry, star. Making an expired image public needs a new expires value."},
		func(ctx context.Context, req *mcp.CallToolRequest, in updateIn) (*mcp.CallToolResult, ImageInfo, error) {
			code := strings.TrimSpace(in.Code)
			im, err := st.Get(ctx, code)
			if err != nil {
				return nil, ImageInfo{}, userErr(err)
			}
			u := store.Update{Title: in.Title, Description: in.Description, Public: in.Public, Starred: in.Starred,
				SetTags: in.Tags, AddTags: in.AddTags, RemoveTags: in.RemoveTags}
			if in.Album != nil {
				id, err := s.albumID(ctx, *in.Album)
				if err != nil {
					return nil, ImageInfo{}, userErr(err)
				}
				u.AlbumID = &id
			}
			if in.Expires != nil {
				t, err := core.ParseExpiry(*in.Expires, st.Now())
				if err != nil {
					return nil, ImageInfo{}, err
				}
				u.ExpiresAt = &t
			} else if in.Public != nil && *in.Public && im.Expired(st.Now()) {
				return nil, ImageInfo{}, errors.New("this image has expired; pass expires (never, days or a date) to make it public again")
			}
			if err := st.UpdateImage(ctx, code, u); err != nil {
				return nil, ImageInfo{}, userErr(err)
			}
			im, err = st.Get(ctx, code)
			return nil, s.info(im), err
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "trash_image", Description: "Move images to the Trash: their links stop at once. Only the user can empty the Trash; restore_image brings them back."},
		func(ctx context.Context, req *mcp.CallToolRequest, in codesIn) (*mcp.CallToolResult, countOut, error) {
			n, err := st.Trash(ctx, in.Codes)
			return nil, countOut{Done: n}, err
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "restore_image", Description: "Take images out of the Trash."},
		func(ctx context.Context, req *mcp.CallToolRequest, in codesIn) (*mcp.CallToolResult, countOut, error) {
			n, err := st.Restore(ctx, in.Codes)
			return nil, countOut{Done: n}, err
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "delete_image", Description: "Permanently delete images you uploaded through your own temporary upload session (for example a finished test run). Anything else is refused; use trash_image."},
		func(ctx context.Context, req *mcp.CallToolRequest, in codesIn) (*mcp.CallToolResult, countOut, error) {
			n, refused, err := s.app.DeleteAsAgent(ctx, tokenFrom(ctx, req), in.Codes)
			return nil, countOut{Done: n, Refused: refused}, err
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "list_albums", Description: "List folder albums (with image counts) and smart albums (saved rules)."},
		func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, albumsOut, error) {
			out := albumsOut{Albums: []albumOut{}, SmartAlbums: []smartOut{}}
			as, err := st.Albums(ctx)
			if err != nil {
				return nil, out, err
			}
			for _, a := range as {
				out.Albums = append(out.Albums, albumOut{ID: a.ID, Name: a.Name, Count: a.Count})
			}
			ss, err := st.SmartAlbums(ctx)
			for _, a := range ss {
				out.SmartAlbums = append(out.SmartAlbums, smartOut{ID: a.ID, Name: a.Name, Rule: a.Rule})
			}
			return nil, out, err
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "create_album", Description: "Create a folder album. Each image is in at most one folder album."},
		func(ctx context.Context, req *mcp.CallToolRequest, in nameIn) (*mcp.CallToolResult, albumOut, error) {
			a, err := st.CreateAlbum(ctx, in.Name)
			return nil, albumOut{ID: a.ID, Name: a.Name}, userErr(err)
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "rename_album", Description: "Rename a folder album."},
		func(ctx context.Context, req *mcp.CallToolRequest, in renameIn) (*mcp.CallToolResult, albumOut, error) {
			a, err := st.AlbumByName(ctx, in.Name)
			if err != nil {
				return nil, albumOut{}, userErr(err)
			}
			if err := st.RenameAlbum(ctx, a.ID, in.NewName); err != nil {
				return nil, albumOut{}, userErr(err)
			}
			return nil, albumOut{ID: a.ID, Name: strings.TrimSpace(in.NewName)}, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "delete_album", Description: "Delete a folder album. Its images are kept, without an album."},
		func(ctx context.Context, req *mcp.CallToolRequest, in nameIn) (*mcp.CallToolResult, countOut, error) {
			a, err := st.AlbumByName(ctx, in.Name)
			if err != nil {
				return nil, countOut{}, userErr(err)
			}
			return nil, countOut{Done: 1}, st.DeleteAlbum(ctx, a.ID)
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "save_smart_album", Description: "Create or replace (by name) a smart album: a saved rule whose matching images show in it live. Fields and operators: " + ruleHelp() + ". Dates are YYYY-MM-DD; size is megabytes; uploader is a token name, 'me' or 'agent'."},
		func(ctx context.Context, req *mcp.CallToolRequest, in smartIn) (*mcp.CallToolResult, smartOut, error) {
			a, err := st.SaveSmartAlbum(ctx, in.Name, in.Rule)
			if err != nil {
				return nil, smartOut{}, userErr(err)
			}
			return nil, smartOut{ID: a.ID, Name: a.Name, Rule: a.Rule}, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "delete_smart_album", Description: "Delete a smart album (images are not touched)."},
		func(ctx context.Context, req *mcp.CallToolRequest, in nameIn) (*mcp.CallToolResult, countOut, error) {
			a, err := st.SmartAlbum(ctx, 0, in.Name)
			if err != nil {
				return nil, countOut{}, userErr(err)
			}
			return nil, countOut{Done: 1}, st.DeleteSmartAlbum(ctx, a.ID)
		})
	return srv
}

func baseName(n string) string {
	if i := strings.LastIndexAny(n, `/\`); i >= 0 {
		n = n[i+1:]
	}
	if i := strings.LastIndex(n, "."); i > 0 {
		n = n[:i]
	}
	if len(n) > 200 {
		n = n[:200]
	}
	return n
}

// BaseName is exported for the upload handler.
func BaseName(n string) string { return baseName(n) }
