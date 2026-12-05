# Changelog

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
