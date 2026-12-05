# gambar

Image links for AI agents. Your agent uploads a screenshot or photo through MCP and gets back a
short public link, such as `https://img.example.com/KbRtwm4821.png`, to put in a pull request, an
issue or a chat. Camera details and GPS locations are removed from the public file and kept
privately; a dashboard lets you search, organise and clean up everything that was uploaded.

![The gambar dashboard showing a grid of image thumbnails](docs/dashboard.jpg)

## Quick start

```sh
openssl rand -base64 32 > gambar-token          # the first agent token; keep it secret
docker run -d --name gambar -p 127.0.0.1:8080:8080 -v gambar-data:/data \
  -v "$PWD/gambar-token:/run/gambar-token:ro" -e GAMBAR_OPERATOR_TOKEN_FILE=/run/gambar-token \
  ghcr.io/varomnrg/gambar:0.1
claude mcp add --transport http gambar http://127.0.0.1:8080/mcp \
  --header "Authorization: Bearer $(cat gambar-token)"   # or any MCP client
```

Ask your agent to "upload this screenshot to gambar" and open the link. The dashboard is at
<http://127.0.0.1:8080/>; its **Connect** page makes more named tokens (one per agent or computer)
and shows how to add gambar to Claude Desktop and other apps, or gives you one prompt to paste into
your agent so it sets gambar up itself from `/agent-guide.md`. From source: `go run ./cmd/gambar`
(the text search inside images needs `tesseract` on the path).

## Features

- **Upload from agents:** one image with `upload_image`, or hundreds at once: the agent opens an
  upload session and sends files with `curl`, so file bytes never fill its context. 270 screenshots
  take seconds, and server memory stays flat.
- **Public by default, private on request:** each image can be public by link or private; an
  optional expiry (1, 7 or 30 days or a date) makes it private again. Nothing is deleted on a timer.
- **Private details stay private:** EXIF, XMP, IPTC and PNG text blocks are cut out of the public
  file without re-encoding its pixels. They are kept, so you can still see the camera, date and
  location, and download the original byte for byte.
- **Find anything:** search titles, descriptions, tags and the text inside images (read with
  Tesseract, English and Indonesian). Filter by album, tag, uploader, type and visibility.
- **Organise:** tags, folder albums, and smart albums that are saved rules ("public photos with a
  location", "this week's screenshots").
- **Clean up:** a Trash you empty yourself, bulk delete, and disk usage. Agents may permanently
  delete only the temporary test uploads from their own upload sessions.
- **View counts:** daily totals per image and referring sites, without cookies or stored IP
  addresses.
- **One binary, one SQLite file.** PNG, JPEG, WebP, GIF and AVIF, up to 15 MB each.

## Two sites

- **Private** (`GAMBAR_PRIVATE_ADDR`) is your surface: dashboard, MCP and every image, including
  private details. It has no login, so expose it only on a network you trust.
- **Public** (`GAMBAR_PUBLIC_ADDR`, optional) serves only public images, MCP with a token and upload
  sessions. Everything else is 404.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `GAMBAR_DATA_DIR` | `./data` | database and files |
| `GAMBAR_PRIVATE_ADDR` | `127.0.0.1:8080` | private listener |
| `GAMBAR_PUBLIC_ADDR` | empty | public listener; empty disables it |
| `GAMBAR_PRIVATE_BASE_URL` | `http://localhost:8080` | dashboard links |
| `GAMBAR_PUBLIC_BASE_URL` | private URL | image links and upload URLs; required with a public listener |
| `GAMBAR_OPERATOR_TOKEN` / `_FILE` | empty | first agent token, named "operator" (at least 32 characters) |
| `GAMBAR_PUBLIC_CLIENT_IP_HEADER` | empty | client address header from your proxy, e.g. `Cf-Connecting-IP` |
| `GAMBAR_MAX_IMAGE_BYTES` | `15728640` | largest accepted file |
| `GAMBAR_CODE_LETTERS` | `6` | letters in a link code (followed by 4 digits); at least 6 |
| `GAMBAR_OCR` | `tesseract` | text-reading program; empty turns it off |
| `GAMBAR_OCR_LANGS` | `eng+ind` | Tesseract languages |

## Backups

Back up the data volume while gambar is stopped, or copy `gambar.db` with SQLite's `.backup` and the
`img`, `meta` and `thumb` folders. `meta` holds the private details removed from public files.

## Design

The interface uses [rupa](https://github.com/varomnrg/rupa), pinned in `go.mod`.

## License

MIT. See [LICENSE](LICENSE).
