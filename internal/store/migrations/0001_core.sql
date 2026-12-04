CREATE TABLE albums (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL
);

CREATE TABLE smart_albums (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  rule TEXT NOT NULL,
  created_at INTEGER NOT NULL
);

-- Agent tokens: only a SHA-256 of each token is stored.
CREATE TABLE tokens (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  hash BLOB NOT NULL UNIQUE,
  created_at INTEGER NOT NULL,
  last_used_at INTEGER,
  revoked_at INTEGER
);

-- Upload sessions: one MCP call, then plain HTTP uploads to /u/<token> until expires_at.
CREATE TABLE sessions (
  id INTEGER PRIMARY KEY,
  hash BLOB NOT NULL UNIQUE,
  token_id INTEGER NOT NULL REFERENCES tokens(id) ON DELETE CASCADE,
  max_files INTEGER NOT NULL,
  used_files INTEGER NOT NULL DEFAULT 0,
  defaults TEXT NOT NULL,
  temporary INTEGER NOT NULL DEFAULT 0,
  expires_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL
);

CREATE TABLE images (
  code TEXT PRIMARY KEY,
  ext TEXT NOT NULL,
  mime TEXT NOT NULL,
  bytes INTEGER NOT NULL,
  width INTEGER NOT NULL DEFAULT 0,
  height INTEGER NOT NULL DEFAULT 0,
  title TEXT NOT NULL DEFAULT '',
  description TEXT NOT NULL DEFAULT '',
  public INTEGER NOT NULL DEFAULT 1,
  starred INTEGER NOT NULL DEFAULT 0,
  album_id INTEGER REFERENCES albums(id) ON DELETE SET NULL,
  expires_at INTEGER,
  trashed_at INTEGER,
  token_id INTEGER REFERENCES tokens(id) ON DELETE SET NULL,
  session_id INTEGER REFERENCES sessions(id) ON DELETE SET NULL,
  temporary INTEGER NOT NULL DEFAULT 0,
  -- Private photo details (never served publicly).
  camera_make TEXT NOT NULL DEFAULT '',
  camera_model TEXT NOT NULL DEFAULT '',
  lens TEXT NOT NULL DEFAULT '',
  taken_at INTEGER,
  gps_lat REAL,
  gps_lon REAL,
  orientation INTEGER NOT NULL DEFAULT 0,
  xmp TEXT NOT NULL DEFAULT '',
  meta_bytes INTEGER NOT NULL DEFAULT 0,
  ocr_text TEXT NOT NULL DEFAULT '',
  ocr_state TEXT NOT NULL DEFAULT 'pending',
  thumb_state TEXT NOT NULL DEFAULT 'pending',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX images_created ON images(created_at DESC);
CREATE INDEX images_trashed ON images(trashed_at);
CREATE INDEX images_album ON images(album_id);

CREATE TABLE tags (
  code TEXT NOT NULL REFERENCES images(code) ON DELETE CASCADE,
  tag TEXT NOT NULL,
  PRIMARY KEY (code, tag)
);
CREATE INDEX tags_tag ON tags(tag);

CREATE TABLE views_daily (
  code TEXT NOT NULL,
  day TEXT NOT NULL,
  views INTEGER NOT NULL,
  uniques INTEGER NOT NULL,
  PRIMARY KEY (code, day)
);

CREATE TABLE referrers_daily (
  code TEXT NOT NULL,
  day TEXT NOT NULL,
  domain TEXT NOT NULL,
  views INTEGER NOT NULL,
  PRIMARY KEY (code, day, domain)
);

CREATE TABLE settings (key TEXT PRIMARY KEY, value BLOB NOT NULL);

CREATE VIRTUAL TABLE search USING fts5(
  code UNINDEXED, title, description, tags, ocr,
  tokenize = 'unicode61 remove_diacritics 2'
);
