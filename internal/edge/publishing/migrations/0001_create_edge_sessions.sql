-- Sign-ins to publications with the panel's sign-in in front: each is a
-- cookie of the publication's host, kept by the SHA-256 of its secret.
CREATE TABLE edge_sessions (
    hash        TEXT PRIMARY KEY,
    publication TEXT NOT NULL,
    actor       TEXT NOT NULL,
    created     TEXT NOT NULL,
    expires     TEXT NOT NULL
);

CREATE INDEX edge_sessions_expires ON edge_sessions (expires);
CREATE INDEX edge_sessions_publication ON edge_sessions (publication);
