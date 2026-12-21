package federation

import (
	"errors"

	"github.com/nwverse/persona/server/internal/i18n"
)

var (
	errPlainNotAllowed = i18n.Err("hub-peer_dial.plain_not_allowed")
	errNoTLS           = i18n.Err("hub-peer_pair.no_tls")
	errPeerPin         = i18n.Err("hub-peer_dial.pin_mismatch")
	errMeshElection    = errors.New("mesh election could not be committed")
	errHubUnreachable  = errors.New("that hub cannot be reached now")
	errLinkStopping    = errors.New("hub stopping")
	errLinkUnpaired    = errors.New("peer unpaired or credential revoked")
	errDuplicateLink   = errors.New("the two hubs already have a link")
)
