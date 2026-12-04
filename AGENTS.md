# gambar for coding agents

- Go 1.27, pure Go (`CGO_ENABLED=0`; the SQLite driver's full-text search needs it). Text reading
  runs the external `tesseract` program.
- Before UI work, read rupa's `DESIGN.md` for the pinned version (`go list -m github.com/varomnrg/rupa`,
  currently v0.1.1). Use rupa classes and tokens; gambar's own CSS (`internal/web/static/app.css`) is
  layout only and uses rupa tokens for every value.
- Checks: `gofmt -l .`, `go vet ./...`, `go test -race ./...`.
- Public files must never carry metadata blocks (`internal/blocks` tests) and the public router serves
  only public, untrashed, unexpired images (`internal/web` tests). Keep both green.
