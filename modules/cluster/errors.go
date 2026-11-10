package cluster

import (
	"net/http"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// Errors the module answers with. Each has the same English text in
// ui/src/modules/cluster/messages/errors/en.json as error.<code>.
var (
	ErrServerTaken    = i18n.Define("cluster.server_taken", http.StatusConflict, "A server called {value} is in the cluster already.")
	ErrAlreadyJoined  = i18n.Define("cluster.already_joined", http.StatusConflict, "{server} has joined the cluster already, so it needs no join token. Remove it and add it again to join it anew.")
	ErrNotPlaceable   = i18n.Define("cluster.not_placeable", http.StatusUnprocessableEntity, "Nothing new can go on {server}: {reason}.")
	ErrNoServer       = i18n.Define("cluster.no_server", http.StatusUnprocessableEntity, "{server} isn't a server of the cluster.")
	ErrNoCapacity     = i18n.Define("cluster.no_capacity", http.StatusConflict, "No server of the cluster has room for it: {reason}.")
	ErrHubUnavailable = i18n.Define("cluster.hub_unavailable", http.StatusServiceUnavailable, "The cluster's hub isn't running, so servers can't join or connect: {reason}.")
	ErrServerOffline  = i18n.Define("cluster.server_offline", http.StatusConflict, "{server} doesn't answer: its agent isn't connected to the panel.")
	ErrSkew           = i18n.Define("cluster.version_skew", http.StatusConflict, "{server} runs Racksail {version}, which this panel ({panel}) doesn't work with: {reason}.")
	ErrUpgrade        = i18n.Define("cluster.upgrade_failed", http.StatusConflict, "The panel can't upgrade {server}: {reason}.")
	ErrServerHosts    = i18n.Define("cluster.server_hosts", http.StatusConflict, "{count} resources are still placed on {server}, such as {example}. Remove them, or move those that can move to other servers, before removing it.")
	ErrTokenByHand    = i18n.Define("cluster.token_by_hand", http.StatusForbidden, "Join tokens are made only by adding a server or giving it a new join token, which needs the cluster.server.join permission.")
)
