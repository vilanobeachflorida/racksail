package shares

import (
	"net/url"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/capabilities"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// volumeName is what a share calls the volume that holds its data.
const volumeName = "data"

// volumeRequest asks the storage module for a share's volume: in the pool
// the share names, with its quota, its directory belonging to the shares
// group with the set-group-ID bit, so what anyone makes in it stays the
// group's.
func volumeRequest(owner capabilities.Owner, s ShareSpec) capabilities.VolumeRequest {
	return capabilities.VolumeRequest{
		Owner: owner, Name: volumeName, Purpose: capabilities.VolumeShare,
		Pool: s.Pool, QuotaBytes: s.QuotaBytes,
		FileOwner: system.Owner{User: "root", Group: sharesGroup},
		Mode:      0o2775,
	}
}

// addresses are where clients reach a share, for its status.
type addresses struct{ SMB, NFS, WebDAV string }

// shareAddresses returns where a share is reached on a server called host;
// webdavBase is the edge's address for WebDAV, empty while it has none.
func shareAddresses(s ShareSpec, host, path, webdavBase string) addresses {
	var a addresses
	if s.Protocols.SMB {
		a.SMB = `\\` + host + `\` + s.Name
	}
	if s.Protocols.NFS && path != "" {
		a.NFS = host + ":" + path
	}
	if s.Protocols.WebDAV && webdavBase != "" {
		a.WebDAV = strings.TrimSuffix(webdavBase, "/") + "/" + url.PathEscape(s.Name) + "/"
	}
	return a
}
