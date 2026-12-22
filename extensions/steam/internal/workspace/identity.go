package workspace

import (
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"time"
)

type ObjectKind string
type ObjectID string

var (
	ErrObjectRef  = errors.New("invalid workspace object reference")
	ErrContextRef = errors.New("invalid or expired workspace context")
	kindPattern   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	idPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
)

func (kind ObjectKind) Valid() bool { return kindPattern.MatchString(string(kind)) }
func (id ObjectID) Valid() bool     { return idPattern.MatchString(string(id)) }

type ObjectRef struct {
	scope Scope
	kind  ObjectKind
	id    ObjectID
}

func NewObjectRef(scope Scope, kind ObjectKind, id ObjectID) (ObjectRef, error) {
	if scope.key == "" || !kind.Valid() || !id.Valid() {
		return ObjectRef{}, ErrObjectRef
	}
	return ObjectRef{scope: scope, kind: kind, id: id}, nil
}

func (ref ObjectRef) Scope() Scope     { return ref.scope }
func (ref ObjectRef) Kind() ObjectKind { return ref.kind }
func (ref ObjectRef) ID() ObjectID     { return ref.id }

const objectPrefix = "obj1_"

func (ref ObjectRef) String() string {
	if ref == (ObjectRef{}) {
		return ""
	}
	key := ref.scope.key + ":" + string(ref.kind) + ":" + string(ref.id)
	return objectPrefix + base64.RawURLEncoding.EncodeToString([]byte(key))
}

func ParseObjectRef(caller Scope, encoded string) (ObjectRef, error) {
	payload, ok := strings.CutPrefix(encoded, objectPrefix)
	if !ok || len(payload) > base64.RawURLEncoding.EncodedLen(64+1+32+1+128) || strings.ContainsAny(payload, "\r\n") {
		return ObjectRef{}, ErrObjectRef
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(payload)
	if err != nil {
		return ObjectRef{}, ErrObjectRef
	}
	key, rest, _ := strings.Cut(string(raw), ":")
	kind, id, _ := strings.Cut(rest, ":")
	scope := Scope{key: key}
	if !scope.Allows(caller) {
		return ObjectRef{}, ErrScope
	}
	return NewObjectRef(scope, ObjectKind(kind), ObjectID(id))
}

type ContextRef struct {
	target    ObjectRef
	focus     ObjectID
	issuedAt  time.Time
	expiresAt time.Time
}

func NewContextRef(target ObjectRef, focus ObjectID, now time.Time, ttl time.Duration) (ContextRef, error) {
	if target == (ObjectRef{}) || !focus.Valid() || now.IsZero() || ttl <= 0 || ttl > 24*time.Hour {
		return ContextRef{}, ErrContextRef
	}
	return ContextRef{target: target, focus: focus, issuedAt: now, expiresAt: now.Add(ttl)}, nil
}

func (ref ContextRef) Resolve(caller Scope, target ObjectRef, now time.Time) (ObjectID, error) {
	if !ref.target.scope.Allows(caller) {
		return "", ErrScope
	}
	if ref.target != target || now.Before(ref.issuedAt) || !now.Before(ref.expiresAt) {
		return "", ErrContextRef
	}
	return ref.focus, nil
}
