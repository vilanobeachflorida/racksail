-- DMARC aggregate reports and SMTP TLS reports other servers sent about
-- the mail domains, which the mail module collects from the reports
-- address and keeps for the number of days the server's settings say.
CREATE TABLE mail_dmarc_reports (
    id          TEXT PRIMARY KEY,
    domain      TEXT NOT NULL,
    org         TEXT NOT NULL,
    report_id   TEXT NOT NULL,
    begin_at    INTEGER NOT NULL,
    end_at      INTEGER NOT NULL,
    received_at INTEGER NOT NULL,
    messages    INTEGER NOT NULL,
    failed      INTEGER NOT NULL,
    data        TEXT NOT NULL,
    UNIQUE (domain, org, report_id)
);
CREATE INDEX mail_dmarc_reports_domain ON mail_dmarc_reports (domain, end_at);

CREATE TABLE mail_tls_reports (
    id          TEXT PRIMARY KEY,
    domain      TEXT NOT NULL,
    org         TEXT NOT NULL,
    report_id   TEXT NOT NULL,
    begin_at    INTEGER NOT NULL,
    end_at      INTEGER NOT NULL,
    received_at INTEGER NOT NULL,
    successful  INTEGER NOT NULL,
    failed      INTEGER NOT NULL,
    data        TEXT NOT NULL,
    UNIQUE (domain, org, report_id)
);
CREATE INDEX mail_tls_reports_domain ON mail_tls_reports (domain, end_at);
