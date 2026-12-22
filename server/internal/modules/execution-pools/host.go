package executionpools

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The core's types the module names, structurally identical to internal/execpoolhost's aliases.
type (
	settingsStore = interface {
		Setting(ctx context.Context, key string, out any) (bool, error)
		PutSetting(ctx context.Context, key string, v any) error
	}
	execVerdict = interface {
		Spec() proto.ExecutionSpec
		Launcher() string
		WireModel() string
		Blocked() bool
		Level() proto.CombinationLevel
		Rank() int
		Err() error
		Format(lang i18n.Lang) proto.CombinationVerdict
	}
	execDecl = interface {
		Alias(name string) (proto.ExecutionSpec, bool)
		HasRuntime(runtime string) bool
		CheckChannelModel(channel, model string) (displayName string, channelKnown, listed, modelOffered bool, canonical, suffixEffort string)
		Resolve(spec proto.ExecutionSpec, machine string) execVerdict
		MachineIDs() []string
		MachineOnline(id string) bool
		LaunchersForChannel(channel string) []string
	}
)

// Host is what the module asks of the core (internal/execpoolhost.Host, the same methods).
type Host interface {
	Logf(format string, args ...any)
	Settings() settingsStore
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSettings(ctx context.Context, values map[string]any) error
	ExecDecl(ctx context.Context) execDecl
	DeviceIDs(ctx context.Context) []string
	MachineIDByName(ctx context.Context, name string) (string, bool)
	Sessions(ctx context.Context, machineID string) ([]proto.Session, error)
	HeadroomChecker(ctx context.Context) func(machine, launcher, model string, now time.Time) (known bool, h float64, percent float64)
	GroupClaims(group string) int
	TryClaimGroup(group string, active, cap int) (release func(), inFlight int, ok bool)
	PoolOwner(ctx context.Context) func(machineID, sessionID string) string
	NotePoolSession(ctx context.Context, machineID, sessionID, poolID string)
	RequestLang(r *http.Request) i18n.Lang
	AppLang(ctx context.Context, lang string) i18n.Lang
}

// poolReservationStore persists execution-pool concurrency reservations across manager restarts (optional on Host.Settings()).
type poolReservationStore interface {
	PutExecutionPoolReservation(ctx context.Context, reservationKey, poolKey, groupName string, ttl time.Duration) error
	DeleteExecutionPoolReservation(ctx context.Context, reservationKey string) error
	DeleteExpiredExecutionPoolReservation(ctx context.Context, reservationKey string) error
	ListExecutionPoolReservations(ctx context.Context, each func(reservationKey, poolKey, groupName, holder string, writerEpoch int64, remaining time.Duration)) error
}

type poolRestoreFlight struct {
	done chan struct{}
	err  error
}

// Service is the module's layer on one manager (internal/execpoolhost.Layer).
type Service struct {
	h    Host
	mu   sync.Mutex
	book execPoolBook

	resMu          sync.Mutex
	reservations   map[assistantwire.ExecutionPoolReservationID]*poolReservation
	reservationTTL time.Duration
	restoreMu      sync.Mutex
	restoreFlight  *poolRestoreFlight
	restored       atomic.Bool
}

func (s *Service) reservationStore() poolReservationStore {
	if s.h != nil {
		st, _ := s.h.Settings().(poolReservationStore)
		return st
	}
	return nil
}

// New makes the module's layer on h.
func New(h Host) *Service {
	return &Service{
		h:              h,
		reservationTTL: defaultPoolReservationTTL,
	}
}

func (s *Service) logf(format string, args ...any) {
	if s.h != nil {
		s.h.Logf(format, args...)
	}
}

func fullRole(r *http.Request) bool {
	roles := r.Header.Values(assistantwire.RoleHeader)
	return len(roles) == 0 || (len(roles) == 1 && strings.TrimSpace(roles[0]) == "full")
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return decodeBodyInternal(w, r, v, limit, false)
}

func decodeOptionalBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return decodeBodyInternal(w, r, v, limit, true)
}

func decodeBodyInternal(w http.ResponseWriter, r *http.Request, v any, limit int64, allowEmpty bool) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if allowEmpty {
			return nil
		}
		return io.EOF
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("unexpected trailing JSON input")
	}
	return nil
}

func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	apierr.Write(w, http.StatusBadRequest, bad)
}

func queryRevision(r *http.Request) (*int64, bool) {
	vals, present := r.URL.Query()["revision"]
	if !present {
		return nil, true
	}
	if len(vals) != 1 {
		return nil, false
	}
	q := strings.TrimSpace(vals[0])
	if q == "" {
		return nil, false
	}
	n, err := strconv.ParseInt(q, 10, 64)
	if err != nil || n < 0 {
		return nil, false
	}
	return &n, true
}

func badRequest(err error, lang i18n.Lang) error {
	return &rpc.Error{Code: assistantwire.CodeBadRequest, Message: i18n.Localize(err, lang)}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
