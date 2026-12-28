package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// The account has another site, which is deployed and runs PHP. A restore
// stops that while it replaces the site's files, and visitors then get the
// release that was live when it was backed up, not the one they got before.
const shopSite = "shop"

// shopWait is how long visitors may have to wait for the page of a release
// after the panel says that it is live.
var shopWait = 2 * time.Minute

// visitScript asks the server for a site's page as visitors do, by the name
// the site has as long as it has no domain. That has no certificate the world
// knows here.
const visitScript = `# Asks the server for the page of a site.
exec python3 -I - "$1" <<'END'
import http.client, socket, ssl, sys

name = sys.argv[1]
anyone = ssl.create_default_context()
anyone.check_hostname = False
anyone.verify_mode = ssl.CERT_NONE
edge = http.client.HTTPConnection(name, timeout=30)
edge.sock = anyone.wrap_socket(socket.create_connection(("127.0.0.1", 443), 30), server_hostname=name)
edge.request("GET", "/")
answer = edge.getresponse()
print(answer.status, answer.read().decode(errors="replace").strip())
END
`

// openShop makes the site and deploys it a first time.
func (b *backupTrial) openShop(ctx context.Context, scope map[string]string) (string, error) {
	site, err := b.create(ctx, "/web/sites", map[string]any{"scope": scope, "spec": map[string]any{"name": shopSite, "stack": "php", "source": map[string]string{"type": "upload"}}})
	if err != nil {
		return "", fmt.Errorf("making it: %w", err)
	}
	return site, b.deploy(ctx, site, "Eins")
}

// deploy uploads the site with another page, deploys that, and waits until
// visitors get it.
func (b *backupTrial) deploy(ctx context.Context, site, page string) error {
	var zipped bytes.Buffer
	w := zip.NewWriter(&zipped)
	f, err := w.Create("index.php")
	if err == nil {
		// Only PHP says it that way.
		_, err = fmt.Fprintf(f, "<?php echo strtoupper('%s');\n", page)
	}
	if err := errors.Join(err, w.Close()); err != nil {
		return err
	}
	data, err := b.send(ctx, http.MethodPost, "/web/sites/"+site+"/uploads", "application/zip", zipped.Bytes())
	if err != nil {
		return fmt.Errorf("uploading %q: %w", page, err)
	}
	var kept struct{ Upload string }
	if err := json.Unmarshal(data, &kept); err != nil {
		return fmt.Errorf("uploading %q: %w", page, err)
	}
	if err := b.change(ctx, "/web/sites/"+site+"/actions/deploy", map[string]string{"upload": kept.Upload}, b.every); err != nil {
		return fmt.Errorf("deploying %q: %w", page, err)
	}
	return b.shows(ctx, site, page)
}

// shows waits until visitors get a page of the site.
func (b *backupTrial) shows(ctx context.Context, site, page string) error {
	ctx, cancel := context.WithTimeout(ctx, shopWait)
	defer cancel()
	return b.until(ctx, func(ctx context.Context) error {
		var s struct{ Status struct{ URL string } }
		if err := b.call(ctx, http.MethodGet, "/web/sites/"+site, nil, &s); err != nil {
			return err
		}
		got, err := b.script(ctx, visitScript, strings.TrimPrefix(s.Status.URL, "https://"))
		if want := "200 " + strings.ToUpper(page); err == nil && got != want {
			err = fmt.Errorf("visitors get %q, not %q", got, want)
		}
		return err
	})
}

// goBack deploys the site again and restores it from a backup made before
// that, after which everything about it is as it was then.
func (b *backupTrial) goBack(ctx context.Context, site, point string) error {
	live := func() (release string, err error) {
		var s struct{ Spec struct{ Release string } }
		err = b.call(ctx, http.MethodGet, "/web/sites/"+site, nil, &s)
		return s.Spec.Release, err
	}
	was, err := live()
	if err != nil {
		return err
	}
	if err := b.deploy(ctx, site, "Zwei"); err != nil {
		return err
	}
	if _, err := b.bringBack(ctx, map[string]any{"point": point, "resources": []map[string]string{{"id": site}}, "replace": true, "noSnapshot": false}); err != nil {
		return fmt.Errorf("restoring it: %w", err)
	}
	if err := b.shows(ctx, site, "Eins"); err != nil {
		return fmt.Errorf("once it is restored: %w", err)
	}
	if is, err := live(); err != nil || is != was {
		return errors.Join(err, fmt.Errorf("once it is restored, the panel has the release %s live, not %s", is, was))
	}
	return nil
}
