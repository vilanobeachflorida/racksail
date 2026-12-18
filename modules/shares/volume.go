package shares

import (
	"net/url"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
)

// volumeName is what a share calls the volume that holds its data.
const volumeName = "data"

// webdavPublication names the edge's publication of the WebDAV server.
const webdavPublication = "webdav"

// volumeRequest asks the storage module for a share's volume: in the pool
// the share names, with its quota, and its directory belonging to the
// shares' group, which everything that writes to shares acts with, and to
// nobody else on the server. An open share's is open to the server's apps
// too, and one taken in place stays as it is, as does the folder a share
// is made of where it is, which is always open.
func volumeRequest(owner capabilities.Owner, s ShareSpec) capabilities.VolumeRequest {
	req := capabilities.VolumeRequest{
		Owner: owner, Name: volumeName, Purpose: capabilities.VolumeShare,
		Pool: s.Pool, QuotaBytes: s.QuotaBytes,
		FileOwner: shareFiles, Mode: 0o770, Existing: s.Existing,
	}
	if s.OpenFiles {
		req.FileOwner, req.Mode, req.KeepOwner = openFiles, 0o777, true
	}
	return req
}

// addresses are where clients reach a share, for its status.
type addresses struct{ SMB, NFS, WebDAV string }

// shareAddresses returns where a share is reached on a server called host;
// webdavBase is the edge's address for WebDAV, empty while it has none.
func shareAddresses(s ShareSpec, host, path, webdavBase string) addresses {
	var a addresses
	if s.Protocols.SMB && host != "" {
		a.SMB = `\\` + host + `\` + s.Name
	}
	if s.Protocols.NFS && host != "" && path != "" {
		a.NFS = host + ":" + path
	}
	if s.Protocols.WebDAV && webdavBase != "" {
		a.WebDAV = strings.TrimSuffix(webdavBase, "/") + "/" + url.PathEscape(s.Name) + "/"
	}
	return a
}
