#!/usr/bin/env python3
"""Prepares App Store signing through the App Store Connect API (idempotent).

- registers the iPhone, Apple Watch, Live Activity and notification service extension bundle ids,
- enables PUSH_NOTIFICATIONS, USERNOTIFICATIONS_TIMESENSITIVE and HEALTHKIT on the iPhone App ID, APP_GROUPS on it and
  the Live Activity's,
- creates (or rebuilds) the "Persona App Store" / "Persona Watch App Store" / "Persona Live Activity App Store" /
  "Persona Notify App Store" profiles
  with the team's distribution certificate and installs them where Xcode looks,
- with config.json app.siri_calls on (docs/operations/release.md "Siri calls"): also SIRIKIT on the iPhone App ID and the
  SiriKit extension's bundle id and "Persona Call Intents App Store" profile; off, none of them is asked for.

The API key's role (App Manager) can't use cloud-managed signing, so release builds sign manually with
the "Apple Distribution" identity in the login keychain (see docs/operations/release.md).

  python3 scripts/release/asc_signing.py                 # App Store profiles
  python3 scripts/release/asc_signing.py --dev           # also development profiles for registered devices
  python3 scripts/release/asc_signing.py --check         # only report what is there, change nothing; fails when
                                                         # a release would (release.sh runs this first)
  python3 scripts/release/asc_signing.py --only <bundle id>  # just that target (the others' profiles stay untouched)
  python3 scripts/release/asc_signing.py --prune-ci-dev-certificates [--prune-keep N] [--check]
                                                             # revoke old Xcode/API-minted DEVELOPMENT certs so the
                                                             # account never hits the certificate cap (#29873)

The App Group itself (group.<bundle id>, or config.json app.app_group) can't be made or put on an App ID through the
API, only on the developer website (docs/operations/release.md "App Group"): each profile is checked for it, and a missing one
prints those steps.
"""
from __future__ import annotations

import base64
import os
import plistlib
import subprocess
import sys
import tempfile

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
sys.path.insert(0, os.path.dirname(__file__))
from asc import BUNDLE_ID, CONFIG, APIError, create, get_all, request  # noqa: E402
import persona_config  # noqa: E402

APP = BUNDLE_ID
WATCH = APP + ".watchkitapp"
WATCH_WIDGETS = persona_config.watch_widget_bundle_id(CONFIG)
LIVE = APP + ".liveactivity"  # the widget extension drawing the lock screen / Dynamic Island activity
NOTIFY = APP + ".notify"  # the notification service extension opening relayed pushes (docs/operations/push-relay.md)
SHARE = APP + ".share"  # the share extension sending to Persona's main conversation (#4586)
# The SiriKit extension handing "call Persona using Persona" to the app (#9290, apple/siri-calls.yml): only in a build
# with app.siri_calls on, which also signs the app with the Siri entitlement (SIRIKIT on its App ID).
SIRI_CALLS = persona_config.opted_in(CONFIG, "app.siri_calls")
CALL_INTENTS = persona_config.call_intents_bundle_id(CONFIG)
# Meta glasses (app.meta_wearables, docs/apple/meta-glasses.md): the app signs the Wi-Fi hotspot entitlements the
# Wearables SDK streams with, and Associated Domains when the Meta AI app calls back through an https Universal Link.
META = (["HOT_SPOT", "ACCESS_WIFI_INFORMATION"] if persona_config.opted_in(CONFIG, "app.meta_wearables.enabled") else []) \
    + (["ASSOCIATED_DOMAINS"] if persona_config.meta_link_host(CONFIG) else [])
# bundle identifier -> (App ID name, profile name, capabilities)
PROFILES = persona_config.provisioning_profiles(CONFIG)
TARGETS = {
    APP: ("Persona", PROFILES[APP], ["PUSH_NOTIFICATIONS", "USERNOTIFICATIONS_TIMESENSITIVE", "HEALTHKIT", "APP_GROUPS"]
          + (["SIRIKIT"] if SIRI_CALLS else []) + META),
    WATCH: ("Persona Watch", PROFILES[WATCH], ["APP_GROUPS"]),
    WATCH_WIDGETS: ("Persona Watch Widgets", PROFILES[WATCH_WIDGETS], ["APP_GROUPS"]),
    LIVE: ("Persona Live Activity", PROFILES[LIVE], ["APP_GROUPS"]),
    NOTIFY: ("Persona Notify", PROFILES[NOTIFY], []),
    SHARE: ("Persona Share", PROFILES[SHARE], []),
}
if SIRI_CALLS:
    TARGETS[CALL_INTENTS] = ("Persona Call Intents", PROFILES[CALL_INTENTS], [])
# The App Group the app shares the Live Activity's persona with the widget extension through (docs/apple/live-activity.md).
GROUP = persona_config.app_group(CONFIG)
WATCH_GROUP = persona_config.watch_app_group(CONFIG)
TARGET_GROUPS = {APP: GROUP, LIVE: GROUP, WATCH: WATCH_GROUP, WATCH_WIDGETS: WATCH_GROUP}
PROFILE_DIR = os.path.expanduser("~/Library/MobileDevice/Provisioning Profiles")


def bundle_id(identifier: str, name: str, check_only: bool) -> str:
    found = [b for b in get_all("/v1/bundleIds", {"filter[identifier]": identifier})
             if b["attributes"]["identifier"] == identifier]
    if found:
        print("have bundle id", identifier, found[0]["id"])
        return found[0]["id"]
    if check_only:
        sys.exit(f"bundle id {identifier} is not registered yet; run without --check")
    print("register", identifier)
    return create("bundleIds", {"identifier": identifier, "name": name, "platform": "IOS"}, {}, "/v1/bundleIds")["id"]


def ensure_capability(bid: str, capability: str, check_only: bool):
    # This relationship doesn't page (no `limit`).
    have = {c["attributes"]["capabilityType"] for c in request("GET", f"/v1/bundleIds/{bid}/bundleIdCapabilities")["data"]}
    if capability in have:
        print("  have capability", capability)
        return
    if check_only:
        print("  missing capability", capability)
        NOT_READY.append(f"{bid}: capability {capability}")
        return
    print("  enable", capability)
    # PUSH_NOTIFICATIONS, USERNOTIFICATIONS_TIMESENSITIVE and HEALTHKIT take no settings; the API rejects any key we invent
    # ("'PUSH_NOTIFICATIONS' is not a valid value for settings/0/key").
    try:
        create("bundleIdCapabilities", {"capabilityType": capability, "settings": []},
               {"bundleId": ("bundleIds", bid)}, "/v1/bundleIdCapabilities")
    except APIError as e:
        # Entity.attribute.invalid when the capability is not offered back for this App ID.
        sys.exit(f"could not enable {capability}: {e}")


def certificate(kind: str) -> str:
    wanted = ("DISTRIBUTION", "IOS_DISTRIBUTION") if kind == "dist" else ("DEVELOPMENT", "IOS_DEVELOPMENT")
    certs = [c for c in get_all("/v1/certificates") if c["attributes"]["certificateType"] in wanted]
    if not certs:
        sys.exit(f"No {'distribution' if kind == 'dist' else 'development'} certificate in the team: create one first "
                 "(see docs/operations/release.md).")
    return max(certs, key=lambda c: c["attributes"]["expirationDate"])["id"]


# xcodebuild -allowProvisioningUpdates (used by ios-release.yml with the ASC API key) mints this exact
# DEVELOPMENT certificate on every fresh runner: the temporary keychain holds only the Distribution identity from the
# P12 secret, so the archive asks Xcode to create a new development certificate each time. They accumulate until the
# team hits the ASC certificate cap and later archives fail in signing preparation (#29873). The name is stable on the
# wire ("Apple Development: Created via API"; the common name additionally carries the API key id).
CI_DEVELOPMENT_CERTIFICATE_NAME = "Apple Development: Created via API"
# Keep this many newest CI-minted development certificates. The run that just minted its certificate may still be
# archiving, and one spare covers the next queued run's signing prep; every older CI cert is safe to revoke because no
# runner keychain retains its private key across jobs.
KEEP_CI_DEVELOPMENT_CERTIFICATES = 2


def prune_ci_development_certificates(keep: int = KEEP_CI_DEVELOPMENT_CERTIFICATES, check_only: bool = False) -> list:
    """Revoke oldest CI-minted DEVELOPMENT certs beyond the newest ``keep``.

    The selector is deliberately exact: certificateType DEVELOPMENT plus the exact Xcode/API-generated name. Owner
    development certificates ("Apple Development: <name>"), Distribution, Mac Installer and Developer ID certificates
    can never match. ASC exposes no createdDate on certificates; API-created certs share a one-year lifetime, so later
    expiration dates order by creation. Returns the ids selected for revocation.
    """
    if keep < 0:
        raise ValueError(f"keep must be >= 0, got {keep}")
    certs = [c for c in get_all("/v1/certificates")
             if c["attributes"].get("certificateType") == "DEVELOPMENT"
             and c["attributes"].get("name") == CI_DEVELOPMENT_CERTIFICATE_NAME]
    certs.sort(key=lambda c: c["attributes"].get("expirationDate") or "", reverse=True)
    stale = certs[keep:]
    for cert in stale:
        attrs = cert["attributes"]
        expires = (attrs.get("expirationDate") or "")[:10]
        action = "would revoke" if check_only else "revoke"
        print(f"{action} CI development certificate {cert['id']} (expires {expires})")
        if not check_only:
            request("DELETE", f"/v1/certificates/{cert['id']}")
    if not stale:
        print(f"CI development certificates: {len(certs)} (keeping {keep}); nothing to prune")
    else:
        print(f"CI development certificates: {len(certs)} total, kept {min(keep, len(certs))}, "
              f"{'would revoke' if check_only else 'revoked'} {len(stale)}")
    return [c["id"] for c in stale]


def groups(content: str) -> list:
    """The App Groups a profile (its base64 profileContent) allows."""
    with tempfile.NamedTemporaryFile(suffix=".mobileprovision") as f:
        f.write(base64.b64decode(content))
        f.flush()
        out = subprocess.run(["security", "cms", "-D", "-i", f.name], capture_output=True, check=True).stdout
    return plistlib.loads(out).get("Entitlements", {}).get("com.apple.security.application-groups", [])


MISSING_GROUP = []  # profiles without GROUP although their App ID should have it
# --check: what a release would trip over (a capability the entitlements need, a profile missing or made INVALID by a
# capability change). release.sh runs --check first, so this fails the release before the archive, not at the export.
NOT_READY = []


def profile(bid: str, name: str, cert: str, kind: str = "IOS_APP_STORE", check_only: bool = False,
            group: str | None = None):
    # Includes INVALID ones: changing the App ID's capabilities invalidates profiles, and a stale profile with the
    # same name blocks creating the new one. Recreating is cheap and keeps it in sync with the App ID.
    existing = [p for p in get_all("/v1/profiles", {"filter[name]": name})
                if p["attributes"].get("name") == name and p["attributes"].get("profileType") == kind]
    current = [p for p in existing if p["attributes"]["profileState"] == "ACTIVE"]
    if check_only:
        print("  profile", name, "ACTIVE" if current else "missing or invalid")
        if not current:
            NOT_READY.append(f"profile {name}: missing or invalid")
        if current and group and group not in groups(current[0]["attributes"]["profileContent"]):
            print("  profile", name, "lacks the App Group", group)
            MISSING_GROUP.append(f"{name}: {group}")
        return
    for p in existing:
        request("DELETE", f"/v1/profiles/{p['id']}")
    print("create profile", name)
    body = {"data": {"type": "profiles",
                     "attributes": {"name": name, "profileType": kind},
                     "relationships": {"bundleId": {"data": {"type": "bundleIds", "id": bid}},
                                       "certificates": {"data": [{"type": "certificates", "id": cert}]}}}}
    if kind in ("IOS_APP_DEVELOPMENT", "MAC_CATALYST_APP_DEVELOPMENT"):
        platform = "MAC_OS" if kind.startswith("MAC") else "IOS"
        devices = [d for d in get_all("/v1/devices")
                   if d["attributes"]["status"] == "ENABLED" and d["attributes"]["platform"] == platform]
        body["data"]["relationships"]["devices"] = {"data": [{"type": "devices", "id": d["id"]} for d in devices]}
    created = request("POST", "/v1/profiles", body)["data"]
    os.makedirs(PROFILE_DIR, exist_ok=True)
    path = os.path.join(PROFILE_DIR, f"{created['attributes']['uuid']}.mobileprovision")
    with open(path, "wb") as f:
        f.write(base64.b64decode(created["attributes"]["profileContent"]))
    print("  installed", path)
    if group and group not in groups(created["attributes"]["profileContent"]):
        print("  but it lacks the App Group", group)
        MISSING_GROUP.append(f"{name}: {group}")


def main():
    check_only = "--check" in sys.argv
    only = None
    if "--only" in sys.argv:
        idx = sys.argv.index("--only")
        if idx + 1 >= len(sys.argv) or not sys.argv[idx + 1] or sys.argv[idx + 1].startswith("-"):
            sys.exit("--only requires a bundle identifier")
        only = sys.argv[idx + 1]
    if "--prune-ci-dev-certificates" in sys.argv:
        keep = KEEP_CI_DEVELOPMENT_CERTIFICATES
        if "--prune-keep" in sys.argv:
            idx = sys.argv.index("--prune-keep")
            if idx + 1 >= len(sys.argv):
                sys.exit("--prune-keep requires a non-negative integer")
            try:
                keep = int(sys.argv[idx + 1])
            except ValueError:
                sys.exit(f"--prune-keep must be a non-negative integer, got {sys.argv[idx + 1]!r}")
            if keep < 0:
                sys.exit(f"--prune-keep must be >= 0, got {keep}")
        prune_ci_development_certificates(keep=keep, check_only=check_only)
        # The prune is a standalone maintenance action; do not also rebuild profiles unless asked.
        if "--profiles" not in sys.argv:
            return
    cert = certificate("dist")
    print("distribution certificate", cert)
    ids = {}
    for identifier, (name, profile_name, capabilities) in TARGETS.items():
        if only and identifier != only:
            continue
        print(identifier)
        bid = bundle_id(identifier, name, check_only)
        ids[identifier] = bid
        for capability in capabilities:
            ensure_capability(bid, capability, check_only)
        profile(bid, profile_name, cert, check_only=check_only, group=TARGET_GROUPS.get(identifier))
    if "--dev" in sys.argv:
        dev = certificate("dev")
        for identifier, (name, profile_name, capabilities) in TARGETS.items():
            if identifier not in ids:
                continue
            # Custom distribution names need a distinct development name too: reusing one would delete the store profile.
            development_name = (profile_name.replace("App Store", "Development") if "App Store" in profile_name
                                else profile_name + " Development")
            profile(ids[identifier], development_name, dev,
                    "IOS_APP_DEVELOPMENT", check_only, group=TARGET_GROUPS.get(identifier))
    if NOT_READY:
        sys.exit(f"""
Signing is not ready for a release: {"; ".join(NOT_READY)}.
Run python3 scripts/release/asc_signing.py (with --dev too if you sign development builds with these profiles).""")
    if MISSING_GROUP:
        sys.exit(f"""
{len(MISSING_GROUP)} profile(s) without their required App Group: {", ".join(MISSING_GROUP)}.
The API can't make an App Group or put one on an App ID. On developer.apple.com › Certificates, Identifiers & Profiles:
  1. Register {GROUP} and attach it to {APP} and {LIVE}.
  2. Register {WATCH_GROUP} and attach it to {WATCH} and {WATCH_WIDGETS}.
Then run this again (docs/operations/release.md "App Group").""")
    if not check_only:
        print("\nDone. Release builds sign with these profiles (release.sh generates the export options from the config).")


if __name__ == "__main__":
    try:
        main()
    except APIError as e:
        sys.exit(str(e))
