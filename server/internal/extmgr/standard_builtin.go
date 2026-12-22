package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

type SeedImporter func(context.Context, pgx.Tx, extension.Record, *storage.Seed) (bool, error)

const recordingExtensionID = "recording"

// errRecordingCandidateOff is the temporary Wave C5b seal on the standard recording process. The legacy
// recordinghost writer remains the only production writer until the explicit C5d cutover.
var errRecordingCandidateOff = errors.New("standard recording runtime is off until the explicit writer cutover")

func BuiltinSeed(marker string, importer SeedImporter, retire func(context.Context, pgx.Tx) error) extension.BuiltinBootstrap {
	return func(ctx context.Context, store extension.Store, row extension.Record, checkEnable func() error) error {
		database, ok := store.(*db.DB)
		if !ok {
			return storage.ErrUnavailable
		}
		return database.BootstrapBuiltin(ctx, row, marker, func(tx pgx.Tx) (bool, json.RawMessage, error) {
			seed := storage.NewSeed(row.Granted.Storage)
			enabled, err := importer(ctx, tx, row, seed)
			if err == nil && enabled {
				err = checkEnable()
			}
			if err != nil {
				return false, nil, err
			}
			data, err := seed.Encode()
			return enabled, data, err
		}, retire)
	}
}

func (h *Manager) addStandardBuiltins(reg *extension.Registry) {
	for _, desc := range builtinext.StandardExtensions(moduleswitch.Set{}) {
		if err := h.addStandardBuiltin(reg, desc); err != nil {
			h.logf("standard extension %s: %v", desc.Subcommand, err)
		}
	}
}

func (h *Manager) addStandardBuiltin(reg *extension.Registry, desc builtinext.StandardExtension) error {
	manifest, err := extension.Parse(desc.Manifest)
	if err != nil {
		return err
	}
	off := builtinext.ProgramOff(h.modules(), desc.Subcommand)
	liveSwitch := manifest.ID == githubwire.ID || manifest.ID == mailID
	if off && !liveSwitch {
		reg.HoldModule(manifest.ID, true)
		return nil
	}
	if manifest.Runtime == nil || manifest.Runtime.IsDeno() || len(manifest.Runtime.Args) != 0 {
		return errors.New("standard built-ins require a process runtime with no command-line arguments")
	}
	translations := extension.Translations{}
	for _, lang := range i18n.Langs {
		if raw, exists := desc.Locales[string(lang)]; exists {
			translation, err := extension.ParseTranslation(raw)
			if err != nil {
				return fmt.Errorf("%s/%s.json: %w", extension.L10nDir, lang, err)
			}
			translations[lang] = translation
		}
	}
	manifest.Runtime.Command = extension.Command{Path: "personad"}
	manifest.Runtime.Args = []string{desc.Subcommand}
	if manifest.ID == imessageExtensionID {
		err = addIMessageBuiltin(reg, manifest)
	} else {
		err = reg.AddStandardBuiltin(manifest, desc.EnabledByDefault, translations)
	}
	if err != nil {
		return err
	}
	if manifest.ID == recordingExtensionID {
		// Keep the owner's stored enabled row intact for the later explicit cutover, but never let this C5b build
		// restore and start the candidate from it.
		reg.KeepOff(recordingExtensionID, errRecordingCandidateOff)
	}
	if !desc.DisableBuiltinHandoff {
		reg.AllowBuiltinHandoff(manifest.ID)
		if desc.AutoHandoff {
			reg.AllowAutoBuiltinHandoff(manifest.ID)
		}
		if manifest.ID == githubwire.ID {
			reg.CheckPreexisting = h.checkPreexistingConnector
		}
	}
	// An off hold blocks registration. Record it afterward so a live enable can restore the built-in.
	// An on hold lets loadHandoff distinguish the owner's existing install from a built-in handoff.
	if liveSwitch {
		reg.HoldModule(manifest.ID, off)
	}
	return nil
}

// GitHub's account belongs to the connector. Only a local package from the
// verified official catalog may keep the slot or pass its settings to the
// built-in. The older program itself never receives the account.
func (h *Manager) checkPreexistingConnector(p *extension.Extension) (bool, error) {
	rec, m := p.Record, p.Full
	if rec.ID != githubwire.ID {
		return false, nil
	}
	if rec.Remote != nil || rec.StorageKey() != rec.ID || m.ID != rec.ID || m.Version != rec.Version ||
		!slices.Contains(m.Items("connectors"), rec.ID) || !rec.Granted.Covers(m.Permissions) || !h.signedOfficialPackage(rec) {
		return false, extension.ErrIdentity
	}
	return !githubHandoff(m), nil
}
