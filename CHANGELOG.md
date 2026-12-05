# Changelog

## 0.1.3 (2026-12-05)

- Fix: saving on the dashboard was still refused in some browsers. The page set its own
  no-referrer policy, so form posts said "Origin: null". The meta tag is gone, and the cross-site
  check now uses Go's `CrossOriginProtection` (Sec-Fetch-Site, then Origin).
- Agent guide at `/agent-guide.md` on both sites: what gambar is, how to connect every common
  agent, how to upload one or many images, and the rules.
- Connect page: a "Let your agent set it up" prompt to copy; right after you create a token, the
  prompt includes it.

## 0.1.2 (2026-12-05)

- Pages are centred on wide screens (rupa v0.1.2); image pages use a wider layout to show more
  images per row.
- rupa's asset path follows the version in go.mod, so dependency updates need no code change.

## 0.1.1 (2026-12-05)

- Fix: saving changes on the dashboard no longer fails with "cross-site request refused" in
  browsers (pages now send their own origin on form posts).

## 0.1.0 (2026-12-04)

First release.

- Upload images through MCP (`upload_image`) or upload sessions (`create_upload_session` and
  `curl`), and get short public links.
- Metadata blocks are removed from public files and kept privately; originals can be downloaded.
- Dashboard: search (including text inside images), filters, stars, tags, folder albums, smart
  albums, Trash, bulk actions, agent tokens, connection guides and disk usage.
- Expiry makes an image private; nothing is deleted automatically.
- View counts without cookies or stored IP addresses.
