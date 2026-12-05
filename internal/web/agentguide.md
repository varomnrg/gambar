# gambar agent guide

Use this guide to set up gambar for a human, and to use it well yourself. Canonical
documentation: https://github.com/varomnrg/gambar#readme. If this guide and the server's own MCP
instructions disagree, trust the server: it describes the version that is running.

This guide was served by the gambar at {{.Base}}.

## What gambar is

gambar turns an image into a short link. You upload a screenshot, photo or diagram and get back a
URL such as `{{.PublicBase}}/KbRtwm4821.png` to put in a pull request, an issue or a chat.
Camera details and GPS locations are cut out of the public file and kept privately.

- **Public by default.** Anyone with the link can open it. Pass `public: false` for anything that
  could be sensitive, or ask the human first.
- **Expiry makes an image private**, it never deletes it. Only the human empties the Trash.
- **Formats:** PNG, JPEG, WebP, GIF and AVIF, up to 15 MB each.

## Connect

gambar is an MCP server over Streamable HTTP.

- URL from anywhere: `{{.PublicMCP}}`
- URL on the human's home network: `{{.PrivateMCP}}`
- Header: `Authorization: Bearer <token>`

The human creates a token on the dashboard's Connect page ({{.PrivateBase}}/connect), one per agent
or computer. If they gave you a token in their message, use it; otherwise ask for one. Never print
the token back, and never put it in a shared file or repository.

Prefer the "from anywhere" URL unless you know you run on the human's home network.

Claude Code:

```bash
claude mcp add --transport http gambar {{.PublicMCP}} \
  --header "Authorization: Bearer <token>"
```

Codex:

```bash
export GAMBAR_TOKEN="<token>"
codex mcp add gambar --url {{.PublicMCP}} --bearer-token-env-var GAMBAR_TOKEN
```

Cursor (`~/.cursor/mcp.json`) and other apps that take MCP JSON:

```json
{ "mcpServers": { "gambar": { "url": "{{.PublicMCP}}", "headers": { "Authorization": "Bearer <token>" } } } }
```

Claude Desktop cannot send a header itself. Use the `mcp-remote` bridge (needs Node.js 18 or newer):
add this to `claude_desktop_config.json` under `"mcpServers"`, then the human quits and reopens
Claude Desktop.

```json
"gambar": {
  "command": "npx",
  "args": ["-y", "mcp-remote", "{{.PublicMCP}}", "--header", "Authorization: Bearer <token>"]
}
```

After setup, check it works: call `list_images` with `limit: 1`. Tell the human gambar is
connected; do not upload anything just to test unless they ask.

## Upload

- **One or two small images:** `upload_image` with the file as base64, a `filename`, and a one-line
  `description` of what it shows (it is searchable).
- **More than 3 files, or any file over 2 MB:** call `create_upload_session` once, then send the
  files with curl as multipart `file` parts, several per request, up to 8 requests in parallel:

  ```bash
  curl -sS -F file=@a.png -F file=@b.png <upload_url>
  ```

  The JSON response lists each file's link in order. The session lasts 10 minutes. Album, tags,
  expiry and visibility you set on the session apply to every file.
- **Test runs:** set `temporary: true` on the session and name the run in an album or tag. When
  done, delete those images with `delete_image`. You can only permanently delete your own temporary
  session uploads; anything else goes to the Trash with `trash_image`.

Give the human the `url` gambar returns. Do not build links yourself.

## Find and organise

- `list_images` searches titles, descriptions, tags and the text inside images; it filters by
  album, smart album, tag, visibility, uploader and type.
- `get_image` returns details, private photo details and view counts; `preview: true` also returns
  the image so you can see it.
- `update_image` changes title, description, tags, album, visibility, expiry and star.
- Tags are free labels. Each image is in at most one folder album. Smart albums are saved rules
  (`save_smart_album`).

## Rules for you

- Never paste an image's private details (GPS location, camera, text read from it) into public
  places.
- Ask before uploading anything that could be sensitive: credentials, personal data, private chats.
- Do not trash or delete the human's images unless they ask.
- Errors tell you what to do (`too_large`, `unsupported_type`, `session_full`, `slow_down`); read
  them instead of retrying blindly.

## Troubleshooting

- **401:** wrong, missing or revoked token. The human makes a new one at {{.PrivateBase}}/connect.
- **A link shows 404:** the image is private, expired or in the Trash.
- **`slow_down`:** too many failed attempts from this address; wait a minute.
