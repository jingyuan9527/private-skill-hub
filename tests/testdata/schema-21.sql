CREATE TABLE repository (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    id TEXT NOT NULL,
    created_at TEXT NOT NULL
);
ALTER TABLE repository ADD COLUMN display_name TEXT NOT NULL DEFAULT '';
CREATE TABLE login_throttle (
    client_key TEXT PRIMARY KEY,
    failures INTEGER NOT NULL CHECK (failures >= 0),
    blocked_until TEXT NOT NULL
);
CREATE TABLE skills (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    summary TEXT NOT NULL,
    category TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE TABLE skill_versions (
    skill_id TEXT NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
    number INTEGER NOT NULL CHECK (number > 0),
    created_at TEXT NOT NULL,
    source TEXT NOT NULL,
    content_digest TEXT NOT NULL,
    PRIMARY KEY (skill_id, number)
);
CREATE TABLE skill_files (
    skill_id TEXT NOT NULL,
    version_number INTEGER NOT NULL,
    path TEXT NOT NULL,
    content BLOB NOT NULL,
    PRIMARY KEY (skill_id, version_number, path),
    FOREIGN KEY (skill_id, version_number) REFERENCES skill_versions(skill_id, number) ON DELETE CASCADE
);
ALTER TABLE skills ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE skill_files ADD COLUMN mode INTEGER NOT NULL DEFAULT 420;
ALTER TABLE skill_versions ADD COLUMN original_source TEXT NOT NULL DEFAULT 'web';
ALTER TABLE skill_versions ADD COLUMN restored_from INTEGER NOT NULL DEFAULT 0;
ALTER TABLE skill_versions ADD COLUMN source_repository_url TEXT NOT NULL DEFAULT '';
ALTER TABLE skill_versions ADD COLUMN source_directory TEXT NOT NULL DEFAULT '';
ALTER TABLE skill_versions ADD COLUMN source_commit TEXT NOT NULL DEFAULT '';
ALTER TABLE skill_versions ADD COLUMN source_url TEXT NOT NULL DEFAULT '';
ALTER TABLE skill_versions ADD COLUMN source_imported_at TEXT NOT NULL DEFAULT '';
CREATE TABLE categories (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    active INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL
);
CREATE TABLE tags (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    active INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL
);
CREATE TABLE skill_tags (
    skill_id TEXT NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
    tag_id TEXT NOT NULL REFERENCES tags(id) ON DELETE RESTRICT,
    PRIMARY KEY (skill_id, tag_id)
);
ALTER TABLE skills ADD COLUMN category_id TEXT REFERENCES categories(id);
ALTER TABLE skills ADD COLUMN archived_at TEXT;
CREATE TABLE share_links (
    id TEXT PRIMARY KEY,
    skill_id TEXT NOT NULL REFERENCES skills(id) ON DELETE CASCADE,
    version_number INTEGER NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    revoked_at TEXT NOT NULL DEFAULT '',
    FOREIGN KEY (skill_id, version_number) REFERENCES skill_versions(skill_id, number) ON DELETE CASCADE
);
