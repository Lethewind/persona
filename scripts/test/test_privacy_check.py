from contextlib import redirect_stderr
import hashlib
import importlib.util
import io
import ipaddress
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch


SCRIPTS = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("privacy_check", SCRIPTS / "privacy_check.py")
pc = importlib.util.module_from_spec(spec)
spec.loader.exec_module(pc)

PUBLIC_URL = "https://registry.npmjs.org/sample/-/sample-1.0.0.tgz"
UNAPPROVED_URL = "https://registry.example.invalid/sample/-/sample-1.0.0.tgz"
# Split so the repository scan of this file does not flag it.
PRIVATE_IP = "10." + "20.30.40"
PUBLIC_ATTRIBUTION_EMAIL = "author@" + "thirdparty.org"


def lockfile(source=PUBLIC_URL, version=3, link=False):
    package = {"version": "1.0.0", "resolved": source}
    if link:
        package["link"] = True
    if version == 1:
        return {"lockfileVersion": version, "dependencies": {"sample": package}}
    return {"lockfileVersion": version, "packages": {"node_modules/sample": package}}


class NpmSourceTests(unittest.TestCase):
    def test_public_registry(self):
        for url in [PUBLIC_URL, PUBLIC_URL.replace("sample/-/sample", "@scope/sample/-/sample"),
                    PUBLIC_URL.replace("registry.npmjs.org", "REGISTRY.NPMJS.ORG:443")]:
            with self.subTest(url=url):
                self.assertTrue(pc.npm_source_allowed(url))

    def test_unapproved_remote_sources(self):
        urls = [UNAPPROVED_URL, PUBLIC_URL.replace("https:", "http:"),
                PUBLIC_URL.replace("registry.npmjs.org", "registry.npmjs.org.example.invalid"),
                PUBLIC_URL.replace("registry.npmjs.org", "registry%2enpmjs.org"),
                PUBLIC_URL.replace("registry.npmjs.org", "registry.npmjs.org:8443"),
                PUBLIC_URL.replace("registry.npmjs.org", "registry.npmjs.org:invalid"),
                PUBLIC_URL.replace("registry.npmjs.org", "user:secret-placeholder" + "@" + "registry.npmjs.org"),
                PUBLIC_URL + "?token=secret-placeholder", PUBLIC_URL + "#secret-placeholder",
                "//registry.example.invalid/sample.tgz", "https://localhost/sample.tgz",
                "git+ssh://git@code.example.invalid/sample.git", "https://[invalid/sample.tgz",
                "https://registry.npmjs.org／registry.example.invalid/sample.tgz"]
        for url in urls:
            with self.subTest(url=url):
                self.assertFalse(pc.npm_source_allowed(url))
                self.assertFalse(pc.npm_source_allowed(url, link=True))

    def test_control_characters_and_backslashes(self):
        for char in ["\n", "\r", "\t", "\0", "\x7f", "\\"]:
            with self.subTest(char=repr(char)):
                self.assertFalse(pc.npm_source_allowed(PUBLIC_URL + char))
                self.assertFalse(pc.npm_source_allowed("https://" + char + "registry.npmjs.org/sample.tgz"))

    def test_relative_file_dependencies(self):
        for source in ["file:../sample", "file:vendor/sample", "file:../space%20name"]:
            with self.subTest(source=source):
                self.assertTrue(pc.npm_source_allowed(source))

    def test_workspace_links(self):
        for source in ["packages/sample", "../sample"]:
            with self.subTest(source=source):
                self.assertFalse(pc.npm_source_allowed(source))
                self.assertTrue(pc.npm_source_allowed(source, link=True))

    def test_file_sources_cannot_hide_remote_or_absolute_paths(self):
        for source in ["file://registry.example.invalid/sample", "file:///sample", "file:/sample",
                       "file:%2f%2fregistry.example.invalid/sample", "file:%5c%5cregistry.example.invalid/sample",
                       "file:%252f%252fregistry.example.invalid/sample", "file:https://registry.example.invalid/sample",
                       "file:../sample?token=secret-placeholder", "file:../sample#secret-placeholder",
                       "//registry.example.invalid/sample", "%2f%2fregistry.example.invalid/sample",
                       "file:../bad%0aname", "file:../bad%7fname"]:
            with self.subTest(source=source):
                self.assertFalse(pc.npm_source_allowed(source, link=True))

    def test_empty_or_non_string_source(self):
        for source in ["", None, False, 1, {}, []]:
            with self.subTest(source=source):
                self.assertFalse(pc.npm_source_allowed(source))


class WarmPageCacheTests(unittest.TestCase):
    def test_it_reads_only_regular_files_and_leaves_errors_to_the_scan(self):
        with tempfile.TemporaryDirectory() as root:
            Path(root, "file").write_text("text\n", encoding="utf-8")
            Path(root, "directory").mkdir()
            os.symlink("/dev/zero", Path(root, "link"))  # following it would never end
            with patch.object(pc, "ROOT", root):
                self.assertIsNone(pc.warm_page_cache(["file", "directory", "link", "gone"]))


class CamelJoinTests(unittest.TestCase):
    # A made-up listed word that two ordinary words spell when joined in camel case (#3819).
    WORD = "lamp" + "post"

    def test_a_camel_join_is_not_the_word(self):
        for line in ['static let lampPost = "light.max"', "case .open: Theme.Icon.lampPost", "LampPost.shared"]:
            with self.subTest(line=line):
                self.assertEqual(pc.problems(line, [self.WORD]), [])

    def test_the_word_itself_is_still_found(self):
        for line in ["deploy to lamppost", "host LAMPPOST-2", "Lamppost team", "myLamppost", "lamp" "post.example"]:
            with self.subTest(line=line):
                self.assertEqual(pc.problems(line, [self.WORD]), [self.WORD])

    def test_one_plain_use_beside_a_camel_join_is_found(self):
        self.assertEqual(pc.problems("lampPost and lamppost", [self.WORD]), [self.WORD])

    def test_a_word_listed_with_its_camel_step_matches_every_casing(self):
        listed = "Lamp" + "Post"
        for line in ["lampPost", "lamppost", "LAMPPOST"]:
            with self.subTest(line=line):
                self.assertEqual(pc.problems(line, [listed]), [listed])

    def test_words_with_other_characters_are_unchanged(self):
        host = "lamp" + "-post"
        self.assertEqual(pc.problems("at lamp-Post", [host]), [host])


class BannedNameTests(unittest.TestCase):
    # Built from pieces so the repository scan of this file does not flag it.
    NAMES = [("aster", "gate"), ("open", "lark"), ("open", "wechat"), ("extensions", "internal"), ("corp", "link")]

    def spellings(self, a, b):
        return [a + b, a.upper() + b.upper(), a.capitalize() + b.capitalize(), a + "-" + b, a + "_" + b.upper(),
                a.capitalize() + " " + b.capitalize(), "x" + a + b + "y"]

    def test_every_spelling_is_found_without_configuration(self):
        for a, b in self.NAMES:
            for text in self.spellings(a, b):
                with self.subTest(text=text):
                    found = pc.problems("see " + text + " here", [])
                    self.assertEqual(len(found), 1, found)
                    self.assertTrue(pc.private_kind(found[0]).startswith("banned name"))

    def test_the_parts_alone_are_not_names(self):
        for line in ["the open gate", "an aster", "lark and wechat", "internal extensions", "corporate links"]:
            with self.subTest(line=line):
                self.assertEqual([w for w in pc.problems(line, []) if pc.BANNED_NAMES.fullmatch(w)], [])

    def test_a_name_inside_a_longer_word_is_still_found(self):
        name = "open" + "-" + "lark"
        self.assertEqual(pc.problems(name + "s?", []), [name])

    def test_the_pattern_does_not_spell_itself(self):
        self.assertIsNone(pc.BANNED_NAMES.search(pc.BANNED_NAMES.pattern))

    def test_mixed_case_is_found_and_reported_as_written(self):
        name = "oPeN" + "-" + "LaRk"
        self.assertEqual(pc.problems("uses " + name + " today", []), [name])
        self.assertEqual(pc.problems("x" + name.swapcase() + "s", []), [name.swapcase()])

    def test_lines_whose_lowercase_shifts_or_folds_still_match(self):
        # U+0130 lowers to two characters, so the lowercased copy no longer lines up with the line; U+017F and U+0131
        # are what IGNORECASE also takes for s and i; U+212A lowers to k. All must find what IGNORECASE finds.
        name = "open" + "_" + "lark"
        for text in ["\u0130 " + name, "\u0130\u0130 " + name.upper() + " \u0130", "a\u017fter" + "gate",
                     "extens\u0131ons" + "internal", "open" + "lar\u212a", "\u4e2d\u6587 " + name]:
            with self.subTest(text=text):
                self.assertEqual(pc.problems(text, []), [m.group(0) for m in pc.BANNED_NAMES.finditer(text)])
                self.assertEqual(len(pc.problems(text, [])), 1)

    all_gaps = None  # one sweep over every code point, shared by the two tests below

    @classmethod
    def lowercase_path_gaps(cls, fold_only):
        """Characters on which the lowercase path and IGNORECASE disagree about an ASCII letter, apart from fold_only.
        The path is sound when every character that lowers to one character is taken by IGNORECASE for exactly the
        ASCII letter it lowers to (or for none when it lowers to no ASCII letter)."""
        if cls.all_gaps is None:
            letter_any_case = re.compile("[a-z]", re.IGNORECASE)
            letter = re.compile("[a-z]")  # case-sensitive: what BANNED_NAMES_LOWER sees on the lowercased line
            cls.all_gaps = []
            for code in range(sys.maxunicode + 1):
                char = chr(code)
                low = char.lower()
                if len(low) != 1:
                    continue
                if bool(letter_any_case.fullmatch(char)) != bool(letter.fullmatch(low)) or (
                        letter.fullmatch(low) and not re.fullmatch(low, char, re.IGNORECASE)):
                    cls.all_gaps.append(char)
        return [hex(ord(char)) for char in cls.all_gaps if char not in fold_only]

    def test_case_fold_only_lists_every_character_lower_does_not_cover(self):
        self.assertEqual(self.lowercase_path_gaps(pc.CASE_FOLD_ONLY), [])

    def test_the_gap_check_fails_when_a_fold_only_character_is_left_out(self):
        # Negative control: without the table, or with one entry missing, the check above must catch it.
        self.assertEqual(self.lowercase_path_gaps(()), ["0x131", "0x17f"])
        for char in pc.CASE_FOLD_ONLY:
            with self.subTest(left_out=hex(ord(char))):
                self.assertEqual(self.lowercase_path_gaps([c for c in pc.CASE_FOLD_ONLY if c != char]), [hex(ord(char))])


class AddressHintTests(unittest.TestCase):
    def test_addresses_are_still_found(self):
        short_ip = "10." + "1.2.3"  # one digit in every part: the smallest shape the hint must accept
        for ip in (PRIVATE_IP, short_ip):
            self.assertEqual(pc.problems("host " + ip + ".", []), [ip])
        email = "ops@" + "corp-mail.io"  # split so the repository scan of this file does not flag it
        for address in (email, "x9@" + "9-x.io", "a.%@" + "-x.io"):  # every class the hint takes on either side of @
            self.assertEqual(pc.problems("mail " + address + " now", []), [address])
        self.assertEqual(pc.problems("mail " + email + " now", [], emails=False), [])

    def test_personal_company_and_attribution_emails_are_not_allowlisted(self):
        # #5747: #5559 allow-listed whole domains, which would also let an employee's personal company address through.
        for address in ("employee.name@" + "bytedance.com", "noreply@" + "moonshot.cn", "noreply@" + "moonshot.ai"):
            with self.subTest(address=address):
                self.assertEqual(pc.problems("Co-Authored-By: Someone <" + address + ">", []), [address])

    def test_lines_without_the_hint_have_no_addresses(self):
        for line in ["@Override", "a @ b.io", "v1.2", "1. 2. 3. 4", "x@ example", "end."]:
            with self.subTest(line=line):
                self.assertEqual(pc.problems(line, []), [])


class DsnTests(unittest.TestCase):
    # Built here so the repository scan of this file does not flag a whole DSN.
    KEY = "0123456789abcdef" * 2

    def dsn(self, host, secret=""):
        return "https://" + self.KEY + secret + "@" + host + "/42"

    def test_a_dsn_is_found_whatever_its_host(self):
        for host in ("collector.invalid", "o1.ingest.example.com", "192.0.2.7:9000", "localhost"):
            with self.subTest(host=host):
                self.assertEqual(pc.problems("dsn = " + self.dsn(host), []), [self.dsn(host)[:-3]])

    def test_the_old_form_with_a_secret_is_found(self):
        value = self.dsn("sentry.example.org", ":" + "f" * 32)
        self.assertEqual(pc.problems('SENTRY_DSN="' + value + '"', []), [value[:-3]])

    def test_a_dsn_is_reported_once_and_as_a_dsn(self):
        line = "dsn " + self.dsn("errors.corp-mail.io")
        found = pc.problems(line, [])
        self.assertEqual(len(found), 1)
        self.assertTrue(pc.private_kind(found[0]).startswith("DSN-shaped value"))
        self.assertNotIn(self.KEY, pc.private_kind(found[0]))

    def test_placeholders_and_other_urls_are_not_dsns(self):
        for line in ("https://<key>@<host>/<project>", "https://public@sentry.example.com/1",
                     "http://collector.invalid:4318/v1/traces", "git@" + "example.com:" + self.KEY + ".git",
                     "https://user:" + self.KEY + "@example.com/x", "https://" + self.KEY[:31] + "@example.com/1"):
            with self.subTest(line=line):
                self.assertEqual([w for w in pc.problems(line, []) if pc.DSN.fullmatch(w)], [])


class LoopbackTests(unittest.TestCase):
    def test_build_config_override_cannot_read_hub_credentials(self):
        with tempfile.TemporaryDirectory(prefix="privacy-check-test-") as temp:
            home = Path(temp)
            runtime = home / ".persona"
            runtime.mkdir()
            config = runtime / "hub.json"
            config.write_text('{"token":"fixture-runtime-value"}', encoding="utf-8")
            alias = home / "build.json"
            alias.symlink_to(config)
            overrides = {"XDG_CONFIG_HOME": str(home / ".config"), "PERSONA_CONFIG": str(config),
                         pc.CONFIG_ENV[1]: str(alias)}
            with patch.dict(os.environ, overrides), patch.object(pc, "HOME", str(home)):
                with patch.object(pc, "open", wraps=open, create=True) as opened:
                    pc.config_values()
                self.assertTrue({str(config), str(alias)}.isdisjoint(call.args[0] for call in opened.call_args_list))

    def test_both_config_and_private_word_profiles_are_scanned(self):
        with tempfile.TemporaryDirectory(prefix="privacy-check-test-") as temp:
            home = Path(temp)
            directory = home / '.config/persona'
            directory.mkdir(parents=True)
            (directory / 'config.json').write_text(json.dumps({'machine_label': 'persona-private-label'}), encoding="utf-8")
            (directory / 'private-words.txt').write_text('persona-private-word\n', encoding="utf-8")
            former = home / '.config' / ('jar' + 'vis')
            former.mkdir()
            (former / 'config.json').write_text(json.dumps({'machine_label': 'former-private-label'}), encoding="utf-8")
            (former / 'private-words.txt').write_text('former-private-word\n', encoding="utf-8")
            with patch.object(pc, "HOME", str(home)), patch.object(pc, "ROOT", str(home)):
                words, _ = pc.terms()
            self.assertIn('persona-private-label', words)
            self.assertIn('persona-private-word', words)
            self.assertIn('former-private-label', words)
            self.assertIn('former-private-word', words)

    def test_loopback_values(self):
        for value in ["127.0.0.1", "127.1.2.3", "::1", "[::1]", "0:0:0:0:0:0:0:1",
                      "127.0.0.1:18661", "http://127.0.0.1:18660", "http://127.0.0.1:18660/x", "https://127.0.0.1/",
                      "[::1]:18660", "http://[::1]:18660/", "localhost:8080", "http://localhost:8080/x",
                      " 127.0.0.1:18661 "]:
            with self.subTest(value=value):
                self.assertTrue(pc.loopback(value))
        for value in [PRIVATE_IP, "192.0.2.1", "0.0.0.0", "hub-host", "", PRIVATE_IP + ":8080",
                      "http://" + PRIVATE_IP + ":9000", "http://" + PRIVATE_IP + ":9000/x", "[fd00::1]:18660",
                      "hub-host:18660", "http://hub-host:18660", "127.0.0.1:port", "127.0.0.1:99999",
                      "user@127.0.0.1", "ssh://user@127.0.0.1:22", "localhost.example.com:8080"]:
            with self.subTest(value=value):
                self.assertFalse(pc.loopback(value))

    def test_local_notes_loopback_with_port_is_not_a_word(self):
        with tempfile.TemporaryDirectory(prefix="privacy-check-test-") as temp:
            home = Path(temp)
            spans = ["127.0.0.1:18661", "http://127.0.0.1:18660", "[::1]:18660", PRIVATE_IP + ":8080",
                     "http://" + PRIVATE_IP + ":9000"]
            (home / "CLAUDE.local.md").write_text("".join("- `" + span + "`\n" for span in spans), encoding="utf-8")
            with patch.object(pc, "HOME", str(home)), patch.object(pc, "ROOT", str(home)):
                words, _ = pc.terms()
        for span in spans[:3]:
            self.assertNotIn(span, words)
        self.assertIn(PRIVATE_IP + ":8080", words)
        self.assertIn("http://" + PRIVATE_IP + ":9000", words)
        self.assertEqual(pc.problems("db at 127.0.0.1:18661, hub at http://127.0.0.1:18660/admin", words), [])
        self.assertTrue(pc.problems("db at " + PRIVATE_IP + ":8080", words))

    def test_config_loopback_is_not_a_word(self):
        with tempfile.TemporaryDirectory(prefix="privacy-check-test-") as temp:
            home = Path(temp)
            config = home / ".config/persona/config.json"
            config.parent.mkdir(parents=True)
            config.write_text(json.dumps({"hub": {"url": "http://127.0.0.1:18660"}, "lan_host": PRIVATE_IP,
                                          "local_ipv6": "[::1]"}), encoding="utf-8")
            with patch.object(pc, "HOME", str(home)), patch.object(pc, "ROOT", str(home)):
                words, _ = pc.terms()
        self.assertNotIn("127.0.0.1", words)
        self.assertNotIn("[::1]", words)
        self.assertIn(PRIVATE_IP, words)
        self.assertEqual(pc.problems("hub at http://127.0.0.1:18660 or [::1]", words), [])
        self.assertIn(PRIVATE_IP, pc.problems("other machine at " + PRIVATE_IP, words))

    def test_standard_xcode_path_is_not_a_word(self):
        with tempfile.TemporaryDirectory(prefix="privacy-check-test-") as temp:
            home = Path(temp)
            config = home / ".config/persona/config.json"
            config.parent.mkdir(parents=True)
            own = "/Users/someone/Apps/Xcode-beta.app"
            config.write_text(json.dumps({"xcode": "/Applications/Xcode.app", "machines": [{"xcode": own}],
                                          "label": "/Applications/Private-Label.app"}), encoding="utf-8")
            with patch.object(pc, "HOME", str(home)), patch.object(pc, "ROOT", str(home)):
                words, _ = pc.terms()
        self.assertNotIn("/Applications/Xcode.app", words)
        self.assertIn(own, words)
        self.assertIn("/Applications/Private-Label.app", words)
        self.assertEqual(pc.problems("sudo xcode-select -s /Applications/Xcode.app", words), [])

    def test_ietf_protocol_block_is_not_private(self):
        self.assertEqual(pc.problems('new Set(["100.100.100.200","168.63.129.16","192.0.0.192"])', []), [])
        self.assertIn(PRIVATE_IP, pc.problems("at " + PRIVATE_IP, []))
        home_lan = "192.168." + "1.10"
        self.assertIn(home_lan, pc.problems("at " + home_lan, []))

    def test_cloud_metadata_endpoint_exempt_only_in_repository_scan(self):
        # Build every address from integers: the CI delta guard runs the older scanner from the PR base
        # against added diff lines, and a complete dotted literal on an added line is flagged by that older
        # scanner even though the new scanner exempts the one endpoint. Hex is the same octets without dots.
        metadata_ip = str(ipaddress.IPv4Address(0xA9FEA9FE))
        # Repository scan opts in explicitly.
        self.assertEqual(pc.problems("refuse " + metadata_ip + " in DoH tests", [],
                                     allow_metadata=True), [])
        self.assertEqual([str(ip) for ip in pc.METADATA_IPS], [metadata_ip])
        # problems() is shared with the release bundle scanner, which keeps context-sensitive fail-closed
        # rules: without the opt-in the bare metadata address must still be reported.
        self.assertEqual(pc.problems(metadata_ip, []), [metadata_ip])
        self.assertEqual(pc.problems("hub=" + metadata_ip, []), [metadata_ip])
        # The opt-in exemption is exact-/32: another link-local address must still be flagged.
        other_link_local = str(ipaddress.IPv4Address(0xA9FE0101))
        self.assertEqual(pc.problems("at " + other_link_local, [], allow_metadata=True), [other_link_local])
        # A nearby metadata-style suffix on another host is not covered either.
        lookalike = str(ipaddress.IPv4Address(0xA9FEA9FD))
        self.assertEqual(pc.problems("at " + lookalike, [], allow_metadata=True), [lookalike])

    def test_a_period_next_to_an_address_does_not_hide_it(self):
        # A sentence that ends on an address, or an ellipsis before one (#3924).
        for text in ("hub is at %s." % PRIVATE_IP, "hub is at %s..." % PRIVATE_IP, "...%s" % PRIVATE_IP,
                     "(%s.)" % PRIVATE_IP):
            self.assertIn(PRIVATE_IP, pc.problems(text, []), text)
        # A longer dotted run is a version or an OID, not an address.
        for text in ("v%s.5" % PRIVATE_IP, "1.%s" % PRIVATE_IP, "oid 1.3.%s.7" % PRIVATE_IP):
            self.assertEqual(pc.problems(text, []), [], text)


class ReservedDomainTests(unittest.TestCase):
    """Example domains (RFC 2606, RFC 6761) name nobody: a config that holds one as a placeholder must not make every
    me@example.com in the repository private (#6217)."""

    def test_reserved_values(self):
        for value in ["example.com", "https://example.com", "relay.example.com", "https://relay.example.com:443/x",
                      "EXAMPLE.ORG", "hub.Example.Net:18660", "example", "a.example", "foo.test", "bar.invalid",
                      "x.localhost", "example.com/privacy", " https://example.com/ ", "app.example.com",
                      "com.example.persona.test", "registry.example.invalid"]:
            with self.subTest(value=value):
                self.assertTrue(pc.reserved(value))
        # Lookalikes, a user, a bad port, and bundle ids that end in a reserved TLD (they still name their owner).
        for value in ["notexample.com", "example.com.cn", "example.co", "examples.com", "https://example.com.cn/x",
                      "foo.testing", "hub-host", "", PRIVATE_IP, "ssh://user@relay.example.com",
                      "me@example.com", "relay.example.com:port", "com.someone.persona.test", "com.someone.example"]:
            with self.subTest(value=value):
                self.assertFalse(pc.reserved(value))

    def test_config_reserved_domains_are_not_words(self):
        values = {"publish": {"site_url": "https://example.com"},
                  "app": {"push_relay": "relay.example.com", "bundle_id": "com.someone.persona.test"},
                  "android": {"application_id": "com.example.persona.test"},
                  "endpoint": "https://relay.example.com:443/x",
                  "hosts": ["foo.test", "bar.invalid", "notexample.com", "example.com.cn"]}
        with tempfile.TemporaryDirectory(prefix="privacy-check-test-") as temp:
            home = Path(temp)
            config = home / ".config/persona/config.json"
            config.parent.mkdir(parents=True)
            config.write_text(json.dumps(values), encoding="utf-8")
            with patch.object(pc, "HOME", str(home)), patch.object(pc, "ROOT", str(home)):
                words, _ = pc.terms()
        for value in ["example.com", "relay.example.com", "https://relay.example.com:443/x", "foo.test", "bar.invalid",
                      "com.example.persona.test"]:
            self.assertNotIn(value, words)
        for value in ["notexample.com", "example.com.cn", "com.someone.persona.test"]:
            self.assertIn(value, words)
        self.assertEqual(pc.problems("write to me@example.com, see https://relay.example.com/x", words), [])
        self.assertEqual(pc.problems("the hub is notexample.com", words), ["notexample.com"])


class OrdinaryWordTests(unittest.TestCase):
    """A config value that is an ordinary word (a machine id named after a room) matches every variable, comment and
    environment variable of that name. A `!word` line in private-words.txt marks such a value as not private, and every
    hit names where its value comes from, so a false positive can be told from a leak without printing the value (#1065)."""

    WORD = "attic"  # a made-up machine id
    CODE = ['attic := os.Getenv("PERSONA_ATTIC")', "// the attic machine runs the node", "let attic_id = attic"]

    def scan(self, config, words, home_name=None):
        """pc.term_sources() with only this config and private-words.txt on the machine."""
        with tempfile.TemporaryDirectory(prefix="privacy-check-test-") as temp:
            home = Path(temp)
            if home_name:
                home /= home_name
            directory = home / ".config/persona"
            directory.mkdir(parents=True)
            (directory / "config.json").write_text(json.dumps(config), encoding="utf-8")
            (directory / "private-words.txt").write_text(words, encoding="utf-8")
            env = {k: v for k, v in os.environ.items() if k not in pc.CONFIG_ENV}
            env["XDG_CONFIG_HOME"] = str(home / ".config")
            with patch.object(pc, "HOME", str(home)), patch.object(pc, "ROOT", str(home)), \
                    patch.dict(os.environ, env, clear=True):
                return pc.term_sources()

    def sources(self, config, words=""):
        return self.scan(config, words)[0]

    def words(self, config, words=""):
        return list(self.sources(config, words))

    def machines(self, *ids):
        return {"hub": {"machine": ids[0]}, "machines": [{"id": i, "ssh": i} for i in ids]}

    def test_a_config_word_is_found_without_a_waiver(self):
        words = self.words(self.machines(self.WORD))
        self.assertIn(self.WORD, words)
        for line in self.CODE:
            with self.subTest(line=line):
                self.assertEqual(pc.problems(line, words), [self.WORD])

    def test_a_waived_config_word_is_not_searched(self):
        words = self.words(self.machines(self.WORD, "Cellar"), "# machine ids\n!attic\n !cellar \n")
        self.assertNotIn(self.WORD, words)
        self.assertNotIn("Cellar", words)
        for line in self.CODE + ["the Cellar build"]:
            with self.subTest(line=line):
                self.assertEqual(pc.problems(line, words), [])

    def test_a_waiver_only_takes_back_a_value_made_of_letters(self):
        values = ["attic2", "attic-box", "attic.lan", "/srv/attic", "attic box", "Küche"]
        stderr = io.StringIO()
        with redirect_stderr(stderr):
            words = self.words({"machines": [{"id": v} for v in values]}, "".join("!" + v + "\n" for v in values))
        for value in values:
            with self.subTest(value=value):
                self.assertIn(value, words)
                # A line that is not a waiver keeps what it did before: it is searched as written.
                self.assertIn("!" + value, words)
        self.assertIn("private-words.txt:1:", stderr.getvalue())
        self.assertNotIn("attic", stderr.getvalue())

    def test_a_waiver_does_not_take_back_a_listed_word(self):
        words = self.words(self.machines(self.WORD), "attic\n!attic\n")
        self.assertIn(self.WORD, words)

    def test_every_hit_names_where_its_value_came_from(self):
        config = self.machines(self.WORD)
        config["lan_host"] = "attic.lan"
        config["publish"] = {"site_url": "https://attic.lan/privacy"}
        sources = self.sources(config, "attic-team\n")
        self.assertEqual(sources[self.WORD], ["config hub.machine", "config machines.id", "config machines.ssh"])
        self.assertEqual(sources["attic.lan"], ["config lan_host", "config publish.site_url"])
        self.assertEqual(sources["attic-team"], ["private-words.txt"])
        home = [w for w in sources if w.startswith("/Users/")]
        self.assertEqual([sources[w] for w in home], [["the home directory"]])
        self.assertEqual(pc.private_kind(self.WORD, sources),
                         "private value (5 chars) from config hub.machine, config machines.id, config machines.ssh")
        self.assertEqual(pc.private_kind("attic-team", sources), "private value (10 chars) from private-words.txt")
        self.assertEqual(pc.private_kind("other-value", sources), "private value (11 chars)")

    def test_the_published_persona_service_account_home_is_not_private(self):
        sources = self.scan({}, "", home_name="persona")[0]
        self.assertNotIn("/home/persona", sources)
        self.assertNotIn("/Users/persona", sources)

    def test_the_shared_github_runner_account_home_is_not_private_inside_ci(self):
        # #36079: prebuilt public frameworks embed the shared GitHub runner's
        # macOS/Linux home paths from its public CI image. The account name is
        # fixed and identical on every runner, not an operator value. Build the
        # path literals by concatenation so the delta privacy guard (which scans
        # new lines with the base scanner) does not mistake the public path for a leak.
        mac_home = "/Users/" + "runner"
        linux_home = "/home/" + "runner"
        with patch.dict(os.environ, {"GITHUB_ACTIONS": "true"}):
            sources = self.scan({}, "", home_name="runner")[0]
        self.assertNotIn(linux_home, sources)
        self.assertNotIn(mac_home, sources)

    def test_runner_account_home_is_still_private_off_ci(self):
        # The CI-only exemption must not silence a developer machine whose account is
        # also named the shared CI account.
        mac_home = "/Users/" + "runner"
        linux_home = "/home/" + "runner"
        env = {k: v for k, v in os.environ.items() if k != "GITHUB_ACTIONS"}
        with patch.dict(os.environ, env, clear=False):
            os.environ.pop("GITHUB_ACTIONS", None)
            sources = self.scan({}, "", home_name="runner")[0]
        self.assertEqual(sources[linux_home], ["the home directory"])
        self.assertEqual(sources[mac_home], ["the home directory"])

    def test_another_users_home_is_still_private(self):
        sources = self.scan({}, "", home_name="alice")[0]
        self.assertEqual(sources["/home/alice"], ["the home directory"])
        self.assertEqual(sources["/Users/alice"], ["the home directory"])

    def test_a_key_that_holds_a_value_is_not_printed(self):
        bundle = "com.zorblax.persona"  # a made-up bundle id
        config = self.machines(self.WORD)
        config["app"] = {"bundle_id": bundle}
        config["app_store"] = {"provisioning_profiles": {bundle + ".share": "Zorblax Share Profile"}}
        config["aliases"] = {self.WORD: "zorblax-box", "build.simulator": "zorblax-sim"}
        sources = self.sources(config)
        self.assertEqual(sources["Zorblax Share Profile"], ["config app_store.provisioning_profiles.*"])
        self.assertEqual(sources["zorblax-box"], ["config aliases.*"])
        # The rules that look at a key (os, simulator, url, path) see the whole key, dots and all.
        self.assertEqual(sources["zorblax-sim"], ["config aliases.*"])
        for where in sum(sources.values(), []):
            with self.subTest(where=where):
                self.assertNotIn("zorblax", where)
                self.assertNotIn(self.WORD, where.replace("config ", ""))

    def profile(self, name):
        return {"app_store": {"provisioning_profiles": {"com.example.persona.share": name}}}

    def generic_profile_sources(self, config, words=""):
        with patch.object(pc, "public_profile_labels", return_value=frozenset({"Persona Share App Store"})):
            return self.sources(config, words)

    def test_public_default_and_fixture_profile_labels_are_generic(self):
        root = Path(pc.__file__).parent.parent
        labels = pc.profile_labels((root / "scripts/persona_config.py").read_text(encoding="utf-8"), "provisioning_profiles")
        labels |= pc.profile_labels((root / "scripts/test/fixtures/deployment/persona_config.py.fixture").read_text(encoding="utf-8"), "export_options")
        self.assertIn("Persona Share App Store", labels)
        # The SiriKit extension's default, set only with app.siri_calls on (#9290): pinning it is as generic as the rest.
        self.assertIn("Persona Call Intents App Store", labels)
        self.assertGreater(len(labels), 5)  # The public historical fixture contributes its literal labels too.
        with patch.object(pc, "public_profile_labels", return_value=frozenset(labels)):
            for label in labels:
                with self.subTest(label=label):
                    self.assertNotIn(label, self.words(self.profile(label)))

    def test_custom_profile_labels_and_near_matches_stay_private(self):
        for label in ("Zorblax Share Profile", "Persona Share App Store Personal", " Persona Share App Store"):
            with self.subTest(label=label):
                self.assertIn(label, self.generic_profile_sources(self.profile(label)))

    def test_explicit_private_word_still_protects_a_public_profile_label(self):
        label = "Persona Share App Store"
        sources = self.generic_profile_sources(self.profile(label), label + "\n")
        self.assertEqual(sources[label], ["private-words.txt"])
        self.assertEqual(pc.problems(label, list(sources)), [label])

    def test_public_profile_label_under_another_config_key_stays_private(self):
        label = "Persona Share App Store"
        config = self.profile(label)
        config["account_label"] = label
        self.assertEqual(self.generic_profile_sources(config)[label], ["config account_label"])
        config["api_key"] = label
        self.assertIn("config api_key", self.generic_profile_sources(config)[label])

    def test_nested_profile_values_do_not_get_the_public_label_classification(self):
        label = "Persona Share App Store"
        config = {"app_store": {"provisioning_profiles": {"com.example.persona": {"name": label}}}}
        self.assertIn(label, self.generic_profile_sources(config))

    def test_profile_definition_parser_only_reads_literal_values(self):
        source = '''def provisioning_profiles(cfg):
    profiles = {"literal": "Published App Store", "dynamic": dangerous(), "formatted": f"{secret} App Store"}
    return profiles
'''
        self.assertEqual(pc.profile_labels(source, "provisioning_profiles"), {"Published App Store"})
        self.assertEqual(pc.profile_labels(source, "unrelated"), set())

    def test_profile_fixture_parser_never_evaluates_formatted_fields(self):
        source = '''def export_options(cfg):
    plist = f"<plist><dict><key>provisioningProfiles</key><dict><key>{dangerous()}</key><string>Published Fixture Profile</string><key>dynamic</key><string>{secret} App Store</string></dict></dict></plist>"
'''
        self.assertEqual(pc.profile_labels(source, "export_options"), {"Published Fixture Profile"})

    def test_unpublished_worktree_or_commit_cannot_approve_its_own_profile_label(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            script = root / "scripts/persona_config.py"
            script.parent.mkdir()
            script.write_text('def provisioning_profiles(cfg):\n    profiles = {"app": "Published Profile"}\n', encoding="utf-8")

            def git(*args):
                return subprocess.run(["git", "-C", str(root), "-c", "core.hooksPath=/dev/null",
                                       "-c", "commit.gpgsign=false", "-c", "user.name=Fixture",
                                       "-c", "user.email=me@example.com", *args],
                                      capture_output=True, check=True)

            git("init", "-q")
            git("add", "scripts/persona_config.py")
            git("commit", "-qm", "Public fixture")
            git("update-ref", "refs/remotes/origin/main", "HEAD")
            script.write_text('def provisioning_profiles(cfg):\n    profiles = {"app": "Unpublished Profile"}\n', encoding="utf-8")
            try:
                with patch.object(pc, "__file__", str(root / "scripts/privacy_check.py")):
                    pc.public_profile_labels.cache_clear()
                    self.assertEqual(pc.public_profile_labels(), frozenset({"Published Profile"}))
                    self.assertIn("Unpublished Profile", self.words(self.profile("Unpublished Profile")))
                    git("add", "scripts/persona_config.py")
                    git("commit", "-qm", "Unpublished fixture change")
                    pc.public_profile_labels.cache_clear()
                    self.assertEqual(pc.public_profile_labels(), frozenset({"Published Profile"}))
            finally:
                pc.public_profile_labels.cache_clear()

    def test_malformed_profile_definitions_do_not_waive_names(self):
        self.assertEqual(pc.profile_labels("invalid syntax !", "provisioning_profiles"), set())
        source = 'def export_options(cfg):\n    plist = "<plist><dict>broken"'
        self.assertEqual(pc.profile_labels(source, "export_options"), set())
        source = 'def export_options(cfg):\n    plist = "not a plist"'
        self.assertEqual(pc.profile_labels(source, "export_options"), set())

    def test_standalone_checker_without_public_definitions_waives_nothing(self):
        with tempfile.TemporaryDirectory() as temp:
            try:
                pc.public_profile_labels.cache_clear()
                with patch.object(pc, "__file__", str(Path(temp) / "scripts/privacy_check.py")):
                    self.assertEqual(pc.public_profile_labels(), frozenset())
            finally:
                pc.public_profile_labels.cache_clear()

    def test_the_waiver_hint_only_follows_a_hit_a_waiver_can_take_back(self):
        config = self.machines(self.WORD, "Cellar")
        config["lan_host"] = "attic.lan"
        config["profile"] = "Zorb Share Prod"
        self.assertEqual(self.scan(config, "Cellar\n")[2], {self.WORD})


class AppIdentifierTests(unittest.TestCase):
    """An app identifier (a reverse-DNS value held only under a bundle_id, application_id or app_group key) matches as a
    whole identifier: what the apps derive from it with dots still matches, a longer identifier that only starts the
    same way (a public default committed on purpose) does not (#9461)."""

    BUNDLE = "com.someone.app"  # a made-up bundle id
    DERIVED = ["com.someone.app", "group.com.someone.app", "com.someone.app.watchkitapp.widgets",
               "ABCDE12345.com.someone.app", "COM.SOMEONE.APP", '"com.someone.app"', "(com.someone.app)",
               "apple/com.someone.app.plist", "com.someone.app/"]
    LONGER = ["com.someone.appd", "com.someone.app-node", "com.someone.app_test", "com.someone.apps.x",
              "net.com.someone.appx", "xcom.someone.app", "my-com.someone.app"]

    def scan(self, config, words=""):
        """pc.term_sources() with only this config and private-words.txt on the machine."""
        with tempfile.TemporaryDirectory(prefix="privacy-check-test-") as temp:
            home = Path(temp)
            directory = home / ".config/persona"
            directory.mkdir(parents=True)
            (directory / "config.json").write_text(json.dumps(config), encoding="utf-8")
            (directory / "private-words.txt").write_text(words, encoding="utf-8")
            env = {k: v for k, v in os.environ.items() if k not in pc.CONFIG_ENV}
            env["XDG_CONFIG_HOME"] = str(home / ".config")
            with patch.object(pc, "HOME", str(home)), patch.object(pc, "ROOT", str(home)), \
                    patch.dict(os.environ, env, clear=True):
                return list(pc.term_sources()[0])

    def hits(self, words, text):
        return pc.problems("see " + text + " here", words)

    def test_derived_identifiers_match_and_longer_ones_do_not(self):
        words = self.scan({"app": {"bundle_id": self.BUNDLE}})
        self.assertIn(self.BUNDLE, words)
        for text in self.DERIVED:
            with self.subTest(text=text):
                self.assertEqual(self.hits(words, text), [self.BUNDLE])
        for text in self.LONGER:
            with self.subTest(text=text):
                self.assertEqual(self.hits(words, text), [])
        self.assertEqual(pc.problems("apple/" + self.BUNDLE + ".plist", words), [self.BUNDLE])

    def test_every_app_identifier_key_counts(self):
        for section, key, value in [("app", "watch_widget_bundle_id", "com.someone.widgetkit"),
                                    ("app", "app_group", "group.com.someone.shared"),
                                    ("app", "watch_app_group", "group.com.someone.watch"),
                                    ("android", "application_id", "com.someone.droid")]:
            with self.subTest(key=key):
                words = self.scan({section: {key: value}})
                self.assertIn(value, words)
                self.assertEqual(self.hits(words, value + ".debug"), [value])
                self.assertEqual(self.hits(words, value + "d"), [])

    def test_the_same_value_elsewhere_keeps_the_substring_match(self):
        for config, listed in [({"app": {"bundle_id": self.BUNDLE}, "hosts": [self.BUNDLE]}, ""),
                               ({"app": {"bundle_id": self.BUNDLE}}, self.BUNDLE + "\n")]:
            with self.subTest(config=config, listed=listed):
                words = self.scan(config, listed)
                self.assertEqual(self.hits(words, self.BUNDLE + "d"), [self.BUNDLE])

    def test_other_values_keep_their_matching(self):
        # a dotted host under another key, and an app-identifier key holding something that is no reverse-DNS id
        words = self.scan({"lan_host": "build.someone.net", "app": {"bundle_id": "someoneapp"}})
        self.assertEqual(self.hits(words, "xbuild.someone.network"), ["build.someone.net"])
        self.assertEqual(self.hits(words, "someoneapps"), ["someoneapp"])


class NpmLockTests(unittest.TestCase):
    def test_public_lockfiles(self):
        for version in [1, 2, 3]:
            with self.subTest(version=version):
                self.assertEqual(pc.npm_lock_problems(json.dumps(lockfile(version=version))), [])

    def test_unapproved_lockfiles(self):
        for version in [1, 2, 3]:
            with self.subTest(version=version):
                self.assertEqual(pc.npm_lock_problems(json.dumps(lockfile(UNAPPROVED_URL, version))),
                                 [(1, "unapproved npm source")])

    def test_nested_dependencies_and_both_v2_sections(self):
        nested = lockfile(version=1)
        nested["dependencies"]["sample"]["dependencies"] = {"nested": {"resolved": UNAPPROVED_URL}}
        self.assertEqual(len(pc.npm_lock_problems(json.dumps(nested))), 1)
        combined = lockfile(UNAPPROVED_URL, version=2)
        combined["dependencies"] = nested["dependencies"]
        self.assertEqual(len(pc.npm_lock_problems(json.dumps(combined))), 2)

    def test_file_and_workspace_locks(self):
        self.assertEqual(pc.npm_lock_problems(json.dumps(lockfile("file:../sample"))), [])
        self.assertEqual(pc.npm_lock_problems(json.dumps(lockfile("packages/sample", link=True))), [])
        self.assertTrue(pc.npm_lock_problems(json.dumps(lockfile("packages/sample"))))

    def test_source_line_numbers(self):
        text = json.dumps(lockfile(UNAPPROVED_URL), indent=2)
        expected = next(n for n, line in enumerate(text.splitlines(), 1) if '"resolved"' in line)
        self.assertEqual(pc.npm_lock_problems(text), [(expected, "unapproved npm source")])

    def test_escaped_keys_and_urls(self):
        text = json.dumps(lockfile(UNAPPROVED_URL))
        text = text.replace('"resolved"', '"\\u0072esolved"')
        text = text.replace("registry.example.invalid", "registry\\u002eexample\\u002einvalid")
        self.assertEqual(pc.npm_lock_problems(text), [(1, "unapproved npm source")])

    def test_strings_that_look_like_keys_do_not_change_locations(self):
        data = lockfile(UNAPPROVED_URL)
        data["description"] = '"resolved": "placeholder"'
        self.assertEqual(len(pc.npm_lock_problems(json.dumps(data))), 1)

    def test_malformed_json_and_root(self):
        for text in ["{", "[]", "null", json.dumps(lockfile()) + "\0", '{"resolved": "unterminated}',
                     '{"unused":NaN}', '{"unused":Infinity}', '{"unused":-Infinity}']:
            with self.subTest(text=text):
                self.assertEqual(pc.npm_lock_problems(text), [(1, "invalid npm lockfile")])

    def test_duplicate_keys(self):
        for text in ['{"resolved": "' + UNAPPROVED_URL + '", "resolved": "' + PUBLIC_URL + '"}',
                     '{"name":"first","name":"second"}', '{"name":"first","\\u006eame":"second"}']:
            with self.subTest(text=text):
                self.assertEqual(pc.npm_lock_problems(text), [(1, "invalid npm lockfile")])

    def test_non_string_resolved_fields(self):
        for value in [None, False, 1, {}, []]:
            with self.subTest(value=value):
                self.assertEqual(pc.npm_lock_problems(json.dumps(lockfile(value))),
                                 [(1, "invalid npm resolved field")])

    def test_nested_non_string_resolution_does_not_hide_source(self):
        text = json.dumps(lockfile({"resolved": UNAPPROVED_URL}))
        self.assertEqual(pc.npm_lock_problems(text),
                         [(1, "invalid npm resolved field"), (1, "unapproved npm source")])

    def test_recursion_failure_fails_closed(self):
        text = json.dumps(lockfile())
        with patch.object(pc.json, "loads", side_effect=RecursionError):
            self.assertEqual(pc.npm_lock_problems(text), [(1, "invalid npm lockfile")])
        with patch.object(pc, "npm_resolutions", side_effect=RecursionError):
            self.assertEqual(pc.npm_lock_problems(text), [(1, "invalid npm lockfile")])


class PrivacyCheckIntegrationTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="privacy-check-test-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.repo = self.root / "repo"
        self.home = self.root / "home"
        self.repo.mkdir()
        self.home.mkdir()
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_") and k not in {"PYTHONPATH", "PYTHONHOME"}}
        self.env.update({"HOME": str(self.home), "XDG_CONFIG_HOME": str(self.home / ".config"),
                         "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
                         "GIT_AUTHOR_NAME": "Test User", "GIT_AUTHOR_EMAIL": "test@example.com",
                         "GIT_COMMITTER_NAME": "Test User", "GIT_COMMITTER_EMAIL": "test@example.com"})
        self.git("init", "-q")
        self.git("config", "core.hooksPath", "scripts/hooks")
        self.git("config", "commit.gpgSign", "false")
        self.git("config", "core.autocrlf", "false")
        (self.repo / "scripts").mkdir()
        shutil.copy2(SCRIPTS / "privacy_check.py", self.repo / "scripts/privacy_check.py")
        (self.repo / "scripts/ci").mkdir()
        shutil.copy2(SCRIPTS / "ci/web_privacy_check.py", self.repo / "scripts/ci/web_privacy_check.py")
        shutil.copytree(SCRIPTS / "hooks", self.repo / "scripts/hooks")
        (self.repo / "config.example.json").write_text("{}\n", encoding="utf-8")
        self.git("add", "scripts", "config.example.json")
        self.lock = self.repo / "web/package-lock.json"
        self.lock.parent.mkdir()

    def run_command(self, *args, env=None):
        return subprocess.run(args, cwd=self.repo, env=env or self.env, capture_output=True, encoding="utf-8", timeout=90)

    def git(self, *args):
        result = self.run_command("git", *args)
        if result.returncode:
            self.fail(result.stdout + result.stderr)
        return result

    def write_lock(self, source=PUBLIC_URL):
        self.lock.write_text(json.dumps(lockfile(source), indent=2) + "\n", encoding="utf-8")

    def write_public_attribution_bundle(self, notice_text=None):
        ssh = self.repo / "harmony/native/ssh"
        notice = ssh / "licenses/sample-1.0.0/LICENSE-MIT"
        sdk_notice = ssh / "licenses/sdk-runtime/component/license.txt"
        html = self.repo / "harmony/entry/src/main/resources/rawfile/native-ssh-licenses.html"
        manifest = ssh / "licenses/public-attribution.json"
        notice.parent.mkdir(parents=True, exist_ok=True)
        sdk_notice.parent.mkdir(parents=True, exist_ok=True)
        html.parent.mkdir(parents=True, exist_ok=True)
        notice_bytes = (notice_text if notice_text is not None else
                        "Copyright sample authors.\nContact: " + PUBLIC_ATTRIBUTION_EMAIL + "\n").encode()
        sdk_bytes = b"SDK runtime attribution.\n"
        html_bytes = ("Offline contact: " + PUBLIC_ATTRIBUTION_EMAIL + "\n").encode()
        notice.write_bytes(notice_bytes)
        sdk_notice.write_bytes(sdk_bytes)
        html.write_bytes(html_bytes)

        cargo_inventory = [{
            "name": "sample",
            "version": "1.0.0",
            "authors": [PUBLIC_ATTRIBUTION_EMAIL],
            "notices": [{
                "path": "licenses/sample-1.0.0/LICENSE-MIT",
                "sha256": hashlib.sha256(notice_bytes).hexdigest(),
            }],
        }]
        supplemental_inventory = {
            "schema_version": 1,
            "items": [{
                "name": "SDK runtime",
                "version": "1.0.0",
                "authors": [PUBLIC_ATTRIBUTION_EMAIL],
                "notices": [{
                    "path": "licenses/sdk-runtime/component/license.txt",
                    "sha256": hashlib.sha256(sdk_bytes).hexdigest(),
                }],
            }],
        }
        inventory_paths = [
            "harmony/native/ssh/licenses/locked-inventory.json",
            "harmony/native/ssh/licenses/sdk-runtime/supplemental-inventory.json",
        ]
        inventory_bytes = [
            (json.dumps(cargo_inventory, sort_keys=True, indent=2) + "\n").encode(),
            (json.dumps(supplemental_inventory, sort_keys=True, indent=2) + "\n").encode(),
        ]
        for path, data in zip(inventory_paths, inventory_bytes):
            target = self.repo / path
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)

        manifest_data = {
            "schema_version": 1,
            "inventories": [{
                "path": path,
                "sha256": hashlib.sha256(data).hexdigest(),
            } for path, data in zip(inventory_paths, inventory_bytes)],
            "notices": sorted([
                {"path": "harmony/native/ssh/licenses/sample-1.0.0/LICENSE-MIT",
                 "sha256": hashlib.sha256(notice_bytes).hexdigest()},
                {"path": "harmony/native/ssh/licenses/sdk-runtime/component/license.txt",
                 "sha256": hashlib.sha256(sdk_bytes).hexdigest()},
            ], key=lambda item: item["path"]),
            "generated_html": {
                "path": "harmony/entry/src/main/resources/rawfile/native-ssh-licenses.html",
                "sha256": hashlib.sha256(html_bytes).hexdigest(),
            },
        }
        manifest.write_text(json.dumps(manifest_data, sort_keys=True, indent=2) + "\n", encoding="utf-8")
        return notice, manifest

    def scan(self, *args):
        return self.run_command(sys.executable, str(self.repo / "scripts/privacy_check.py"), *args)

    def assert_blocked(self, result, kind="unapproved npm source"):
        self.assertNotEqual(result.returncode, 0)
        output = result.stdout + result.stderr
        self.assertIn(kind, output)
        self.assertNotIn(UNAPPROVED_URL, output)
        self.assertNotIn("registry.example.invalid", output)

    def test_full_scan_blocks_without_private_configuration(self):
        self.write_lock(UNAPPROVED_URL)
        self.git("add", "web/package-lock.json")
        self.assertFalse((self.home / ".config/persona/config.json").exists())
        self.assertFalse((self.home / ".config/persona/private-words.txt").exists())
        self.assert_blocked(self.scan())

    def test_full_scan_blocks_a_banned_name_in_content_and_path(self):
        name = "aster" + "-" + "gate"
        (self.repo / "notes.md").write_text("Reads quotas from " + name.upper() + ".\n", encoding="utf-8")
        (self.repo / (name + ".txt")).write_text("plain\n", encoding="utf-8")
        self.git("add", "notes.md", name + ".txt")
        result = self.scan()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("notes.md:1: banned name", result.stdout)
        self.assertIn(name + ".txt:path: banned name", result.stdout)

    def test_public_full_scan_passes(self):
        self.write_lock()
        self.git("add", "web/package-lock.json")
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_full_scan_matches_an_app_identifier_as_a_whole_identifier(self):
        # #9461: a private bundle id no longer fails the whole-repo scan on a longer public identifier that starts the
        # same way; what is derived from it with dots still does, and the report never carries the value.
        config = self.home / ".config/persona/config.json"
        config.parent.mkdir(parents=True)
        config.write_text(json.dumps({"app": {"bundle_id": "com.someone.app"}}), encoding="utf-8")
        (self.repo / "signing.go").write_text('// defaults: com.someone.appd, com.someone.app-node\n', encoding="utf-8")
        self.git("add", "signing.go")
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        (self.repo / "entitlements.txt").write_text("group.com.someone.app\n", encoding="utf-8")
        self.git("add", "entitlements.txt")
        result = self.scan()
        self.assertNotEqual(result.returncode, 0)
        output = result.stdout + result.stderr
        self.assertIn("entitlements.txt:1: private value (15 chars) from config app.bundle_id", output)
        self.assertNotIn("signing.go", output)
        self.assertNotIn("com.someone", output)

    def test_public_site_address_is_allowed_only_in_public_entry_points(self):
        config = self.home / ".config/persona/config.json"
        config.parent.mkdir(parents=True)
        config.write_text(json.dumps({"publish": {"site_url": "https://public-site.notexample.com",
                                                    "privacy_url": "https://privacy.notexample.com"},
                                      "lan_host": "hub.notexample.com"}), encoding="utf-8")
        for path in pc.PUBLIC_SITE_DOCS | {"site/public/index.html"}:
            target = self.repo / path
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text("Install from https://public-site.notexample.com.\n", encoding="utf-8")
        (self.repo / "notes.md").write_text(
            "https://public-site.notexample.com https://privacy.notexample.com hub.notexample.com\n", encoding="utf-8")
        (self.repo / "README.md").write_text(
            (self.repo / "README.md").read_text(encoding="utf-8") +
            "Private privacy host: https://privacy.notexample.com; private hub: hub.notexample.com.\n", encoding="utf-8")
        # A name that only starts with an allowed doc does not share its allowance (and carries no value itself, so
        # the report can name it without disclosing anything).
        (self.repo / "README.md.bak").write_text("Install from https://public-site.notexample.com.\n", encoding="utf-8")
        self.git("add", ".")
        result = self.scan()
        self.assertNotEqual(result.returncode, 0)
        output = result.stdout + result.stderr
        self.assertIn("notes.md:1: private value", output)
        self.assertIn("README.md:2: private value", output)
        self.assertIn("README.md.bak:1: private value", output)
        for path in pc.PUBLIC_SITE_DOCS | {"site/public/index.html"}:
            self.assertNotIn(path + ":1:", output)
        self.assertNotIn("notexample", output)

    def test_config_loopback_is_not_flagged_but_private_ip_is(self):
        config = self.home / ".config/persona/config.json"
        config.parent.mkdir(parents=True)
        config.write_text(json.dumps({"hub": {"url": "http://127.0.0.1:18660"}, "lan_host": PRIVATE_IP}), encoding="utf-8")
        (self.repo / "notes.md").write_text("The hub listens on 127.0.0.1:18660.\n", encoding="utf-8")
        self.git("add", "notes.md")
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        (self.repo / "hosts.md").write_text("The other machine is " + PRIVATE_IP + ".\n", encoding="utf-8")
        self.git("add", "hosts.md")
        result = self.scan()
        self.assertNotEqual(result.returncode, 0)
        output = result.stdout + result.stderr
        self.assertIn("hosts.md:1: private IP", output)
        self.assertNotIn("notes.md", output)
        self.assertNotIn(PRIVATE_IP, output)

    def test_local_notes_loopback_with_port_is_not_flagged_but_private_address_is(self):
        (self.repo / "CLAUDE.local.md").write_text("- `127.0.0.1:18661`\n- `http://127.0.0.1:18660`\n- `[::1]:18660`\n"
                                                   "- `" + PRIVATE_IP + ":8080`\n", encoding="utf-8")
        (self.repo / "db.sh").write_text("# default: 127.0.0.1:18661, hub http://127.0.0.1:18660/admin, [::1]:18660\n", encoding="utf-8")
        self.git("add", "db.sh")
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        (self.repo / "hosts.md").write_text("The other machine is " + PRIVATE_IP + ":8080.\n", encoding="utf-8")
        self.git("add", "hosts.md")
        result = self.scan()
        self.assertNotEqual(result.returncode, 0)
        output = result.stdout + result.stderr
        self.assertIn("hosts.md:1:", output)
        self.assertNotIn("db.sh", output)
        self.assertNotIn(PRIVATE_IP, output)

    def test_config_example_domains_are_not_flagged_but_other_hosts_are(self):
        config = self.home / ".config/persona/config.json"
        config.parent.mkdir(parents=True)
        config.write_text(json.dumps({"publish": {"site_url": "https://example.com"},
                                      "app": {"push_relay": "relay.example.com"}, "lan_host": "hub.notexample.com"}), encoding="utf-8")
        (self.repo / "notes.md").write_text("Write to me@example.com; see https://example.com and relay.example.com.\n", encoding="utf-8")
        self.git("add", "notes.md")
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        (self.repo / "hosts.md").write_text("The hub is hub.notexample.com.\n", encoding="utf-8")
        self.git("add", "hosts.md")
        result = self.scan()
        self.assertNotEqual(result.returncode, 0)
        output = result.stdout + result.stderr
        self.assertIn("hosts.md:1: private value", output)
        self.assertNotIn("notes.md", output)
        self.assertNotIn("notexample", output)

    def test_a_config_word_hit_names_its_key_and_a_waiver_clears_it(self):
        word = "attic"  # a made-up machine id that is an ordinary word (#1065)
        config = self.home / ".config/persona/config.json"
        config.parent.mkdir(parents=True)
        config.write_text(json.dumps({"machines": [{"id": word, "ssh": word}], "lan_host": PRIVATE_IP}), encoding="utf-8")
        (self.repo / "node.go").write_text('attic := os.Getenv("PERSONA_ATTIC") // the attic machine\n', encoding="utf-8")
        (self.repo / "hosts.md").write_text("The other machine is " + PRIVATE_IP + ".\n", encoding="utf-8")
        self.git("add", "node.go", "hosts.md")
        message = self.repo / ".git/test-message"
        message.write_text("Read the attic id from the environment\n", encoding="utf-8")
        result = self.scan("--message", str(message))
        self.assertNotEqual(result.returncode, 0)
        output = result.stdout + result.stderr
        self.assertIn("node.go:1: private value (5 chars) from config machines.id, config machines.ssh", output)
        self.assertIn("commit message:1: private value (5 chars) from config machines.id", output)
        self.assertIn("hosts.md:1: private IP from config lan_host", output)
        self.assertIn("!<word>", result.stderr)
        self.assertNotIn(word, output.lower())
        self.assertNotIn(PRIVATE_IP, output)
        (self.home / ".config/persona/private-words.txt").write_text("!" + word + "\n!" + PRIVATE_IP + "\n", encoding="utf-8")
        result = self.scan("--message", str(message))
        output = result.stdout + result.stderr
        self.assertNotIn("node.go", output)
        self.assertNotIn("commit message", output)
        self.assertIn("hosts.md:1: private IP from config lan_host", output)
        self.assertIn("private-words.txt:2:", result.stderr)
        self.assertNotIn("!<word>", result.stderr)  # what is left (an address) no waiver can take back
        self.assertNotIn(PRIVATE_IP, output)
        (self.repo / "hosts.md").unlink()
        self.git("rm", "-q", "--cached", "hosts.md")
        result = self.scan("--message", str(message))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_staged_unsafe_worktree_safe(self):
        self.write_lock(UNAPPROVED_URL)
        self.git("add", "web/package-lock.json")
        self.write_lock()
        self.assert_blocked(self.scan("--staged"))
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_staged_safe_worktree_unsafe(self):
        self.write_lock()
        self.git("add", "web/package-lock.json")
        self.write_lock(UNAPPROVED_URL)
        result = self.scan("--staged")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assert_blocked(self.scan())

    def test_nul_lockfiles_are_not_skipped_as_binary(self):
        self.write_lock()
        with self.lock.open("ab") as file:
            file.write(b"\0")
        self.git("add", "web/package-lock.json")
        self.assert_blocked(self.scan(), "invalid npm lockfile")
        self.assert_blocked(self.scan("--staged"), "invalid npm lockfile")

    def test_invalid_utf8_lockfile_is_rejected(self):
        self.write_lock()
        data = self.lock.read_bytes().replace(b'"version": "1.0.0"', b'"version": "\xff"')
        self.lock.write_bytes(data)
        self.git("add", "web/package-lock.json")
        self.assert_blocked(self.scan(), "invalid npm lockfile")
        self.assert_blocked(self.scan("--staged"), "invalid npm lockfile")

    def test_shrinkwrap_in_another_directory_is_checked(self):
        self.lock = self.repo / "packages/sample/npm-shrinkwrap.json"
        self.lock.parent.mkdir(parents=True)
        self.write_lock(UNAPPROVED_URL)
        self.git("add", "packages")
        self.assert_blocked(self.scan())
        self.assert_blocked(self.scan("--staged"))

    def test_pre_commit_blocks_index_despite_safe_worktree(self):
        self.write_lock(UNAPPROVED_URL)
        self.git("add", "web/package-lock.json")
        self.write_lock()
        result = self.run_command("git", "commit", "-m", "Test dependency source")
        self.assert_blocked(result)
        self.assertNotEqual(self.run_command("git", "rev-parse", "--verify", "HEAD").returncode, 0)

    def test_pre_commit_and_commit_msg_allow_public_lockfile(self):
        self.write_lock()
        self.git("add", "web/package-lock.json")
        self.git("commit", "-m", "Test public dependency source")

    def test_commit_msg_also_checks_staged_lockfile(self):
        self.write_lock(UNAPPROVED_URL)
        self.git("add", "web/package-lock.json")
        self.write_lock()
        message = self.repo / ".git/test-message"
        message.write_text("Test dependency source\n", encoding="utf-8")
        result = self.run_command(str(self.repo / "scripts/hooks/commit-msg"), str(message))
        self.assert_blocked(result)

    def test_commit_msg_keeps_private_word_check_and_redaction(self):
        self.write_lock()
        self.git("add", "web/package-lock.json")
        words = self.home / ".config/persona/private-words.txt"
        words.parent.mkdir(parents=True)
        marker = "private-marker-example"
        words.write_text(marker + "\n", encoding="utf-8")
        result = self.run_command("git", "commit", "-m", "Test " + marker)
        self.assertNotEqual(result.returncode, 0)
        output = result.stdout + result.stderr
        self.assertIn("commit message:1: private value", output)
        self.assertNotIn(marker, output)

    def test_pinned_public_attribution_suppresses_only_email_pattern(self):
        words = self.home / ".config/persona/private-words.txt"
        words.parent.mkdir(parents=True)
        words.write_text("secretbox\n", encoding="utf-8")
        notice, _ = self.write_public_attribution_bundle(
            "Copyright sample authors.\nContact: " + PUBLIC_ATTRIBUTION_EMAIL + "\nsecretbox at " + PRIVATE_IP + "\n")
        self.git("add", "harmony")

        result = self.scan()
        output = result.stdout + result.stderr
        self.assertNotEqual(result.returncode, 0, output)
        self.assertIn("LICENSE-MIT:3: private value", output)
        self.assertIn("LICENSE-MIT:3: private IP", output)
        self.assertNotIn("LICENSE-MIT:2: email", output)
        self.assertNotIn(PUBLIC_ATTRIBUTION_EMAIL, output)

    def test_changed_notice_bytes_do_not_receive_email_exemption(self):
        notice, _ = self.write_public_attribution_bundle()
        self.git("add", "harmony")
        with notice.open("a", encoding="utf-8") as source:
            source.write("Contact: " + PUBLIC_ATTRIBUTION_EMAIL + "\n")
        self.git("add", str(notice.relative_to(self.repo)))

        result = self.scan()
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("LICENSE-MIT:3: email", result.stdout)
        self.assertNotIn(PUBLIC_ATTRIBUTION_EMAIL, result.stdout + result.stderr)

    def test_outside_path_and_invalid_manifest_do_not_receive_exemption(self):
        _, manifest = self.write_public_attribution_bundle()
        outside = self.repo / "harmony/entry/src/main/ets/components/OutsideAttribution.ets"
        outside.parent.mkdir(parents=True, exist_ok=True)
        outside.write_text("Contact: " + PUBLIC_ATTRIBUTION_EMAIL + "\n", encoding="utf-8")
        data = json.loads(manifest.read_text(encoding="utf-8"))
        data["notices"].append({
            "path": "harmony/entry/src/main/ets/components/OutsideAttribution.ets",
            "sha256": hashlib.sha256(outside.read_bytes()).hexdigest(),
        })
        data["notices"].sort(key=lambda item: item["path"])
        manifest.write_text(json.dumps(data, sort_keys=True, indent=2) + "\n", encoding="utf-8")
        self.git("add", "harmony")

        result = self.scan()
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("OutsideAttribution.ets:1: email", result.stdout)

        manifest.write_text("{ invalid json\n", encoding="utf-8")
        result = self.scan()
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("LICENSE-MIT:2: email", result.stdout)

    def test_symlinked_notice_does_not_receive_email_exemption(self):
        notice, _ = self.write_public_attribution_bundle()
        external = self.root / PUBLIC_ATTRIBUTION_EMAIL
        external.write_text("not a repository file\n", encoding="utf-8")
        notice.unlink()
        notice.symlink_to(os.path.relpath(external, notice.parent))
        self.git("add", "-A")

        result = self.scan()
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("LICENSE-MIT:1: email", result.stdout)
        self.assertNotIn(PUBLIC_ATTRIBUTION_EMAIL, result.stdout + result.stderr)

    def test_staged_and_range_scans_use_their_git_snapshot_manifest(self):
        notice, manifest = self.write_public_attribution_bundle()
        self.git("add", "harmony")
        self.git("commit", "-q", "--no-verify", "-m", "base attribution bundle")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")

        self.write_public_attribution_bundle(
            "Copyright sample authors.\nContact: " + PUBLIC_ATTRIBUTION_EMAIL + "\nUpdated attribution.\n")
        self.git("add", "harmony")
        manifest.write_text("{ invalid worktree version\n", encoding="utf-8")

        staged = self.scan("--staged")
        self.assertEqual(staged.returncode, 0, staged.stdout + staged.stderr)
        self.git("commit", "-q", "--no-verify", "-m", "update attribution bundle")
        ranged = self.scan("--range", "origin/main..HEAD")
        self.assertEqual(ranged.returncode, 0, ranged.stdout + ranged.stderr)

    @unittest.skipUnless(shutil.which("npm"), "npm unavailable")
    def test_web_prebuild_blocks_unapproved_lockfile(self):
        shutil.copy2(SCRIPTS.parent / "web/package.json", self.repo / "web/package.json")
        self.write_lock(UNAPPROVED_URL)
        self.git("add", "web")
        result = self.run_command("npm", "--prefix", "web", "run", "check:privacy")
        self.assert_blocked(result)


@unittest.skipUnless(shutil.which("npm"), "npm unavailable")
class WebPrebuildScopeTests(unittest.TestCase):
    WORD = "sample-prebuild-marker"
    run_command = PrivacyCheckIntegrationTests.run_command
    git = PrivacyCheckIntegrationTests.git
    scan = PrivacyCheckIntegrationTests.scan

    def setUp(self):
        PrivacyCheckIntegrationTests.setUp(self)
        words = self.home / ".config/persona/private-words.txt"
        words.parent.mkdir(parents=True)
        words.write_text(self.WORD + "\n", encoding="utf-8")
        web = self.repo / "web"
        (web / "scripts").mkdir(parents=True)
        shutil.copy2(SCRIPTS.parent / "web/package.json", web / "package.json")
        # The real PAKE generator is irrelevant here: reaching this stub proves the privacy step let prebuild through.
        (web / "scripts/build-pake.mjs").write_text(
            "import { writeFileSync } from 'node:fs';\n"
            "writeFileSync(new URL('../pake-ran', import.meta.url), 'ran');\n", encoding="utf-8")
        (self.repo / "old.md").write_text("historical " + self.WORD + "\n", encoding="utf-8")
        self.git("add", "old.md")
        self.git("commit", "-q", "--no-verify", "-m", "base")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.git("checkout", "-q", "-b", "topic")
        (self.repo / "new.md").write_text("clean current line\n", encoding="utf-8")
        self.git("add", "new.md")
        self.git("commit", "-q", "--no-verify", "-m", "clean change")

    def prebuild(self, **env_updates):
        env = dict(self.env)
        for name in ("PRIVACY_CHECK_RANGE", "PRIVACY_GATE_RANGE", "PRIVACY_GATE", "CI_BASE_SHA"):
            env.pop(name, None)
        env.update(env_updates)
        result = self.run_command("npm", "--prefix", "web", "run", "check:privacy", env=env)
        return result, result.returncode == 0

    def assert_clean_and_reached_pake(self, result, reached):
        output = result.stdout + result.stderr
        self.assertEqual(result.returncode, 0, output)
        self.assertTrue(reached, output)
        self.assertNotIn("old.md", output)
        self.assertNotIn(self.WORD, output)

    def assert_blocked_before_pake(self, result, reached):
        output = result.stdout + result.stderr
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("new.md:1: private value", result.stdout)
        self.assertNotIn("old.md", output)
        self.assertNotIn(self.WORD, output)
        self.assertFalse(reached, output)

    def test_clean_range_base_and_gate_ignore_unrelated_history(self):
        # Without an explicit range, web_privacy_check scans staged and unstaged edits instead of full-tree history.
        result, reached = self.prebuild()
        self.assert_clean_and_reached_pake(result, reached)
        # Local npm run prebuild does not block on unrelated tracked history either.
        pre = self.run_command("npm", "--prefix", "web", "run", "prebuild", env=self.env)
        self.assertEqual(pre.returncode, 0, pre.stdout + pre.stderr)
        self.assertTrue((self.repo / "web/pake-ran").exists())

        result, reached = self.prebuild(PRIVACY_CHECK_RANGE="origin/main..HEAD")
        self.assert_clean_and_reached_pake(result, reached)

        result, reached = self.prebuild(PRIVACY_GATE="pass")
        self.assert_clean_and_reached_pake(result, reached)

        base = self.git("rev-parse", "origin/main").stdout.strip()
        result, reached = self.prebuild(CI_BASE_SHA=base)
        self.assert_clean_and_reached_pake(result, reached)

    def test_committed_hit_in_the_range_still_blocks_before_pake(self):
        (self.repo / "new.md").write_text("committed " + self.WORD + "\n", encoding="utf-8")
        self.git("add", "new.md")
        self.git("commit", "-q", "--no-verify", "-m", "private sample")
        result, reached = self.prebuild(PRIVACY_CHECK_RANGE="origin/main..HEAD")
        self.assert_blocked_before_pake(result, reached)

    def test_staged_hit_with_a_clean_worktree_still_blocks_before_pake(self):
        (self.repo / "new.md").write_text("staged " + self.WORD + "\n", encoding="utf-8")
        self.git("add", "new.md")
        (self.repo / "new.md").write_text("clean current line\n", encoding="utf-8")
        result, reached = self.prebuild(PRIVACY_CHECK_RANGE="origin/main..HEAD")
        self.assert_blocked_before_pake(result, reached)

    def test_unstaged_hit_still_blocks_before_pake(self):
        (self.repo / "new.md").write_text("unstaged " + self.WORD + "\n", encoding="utf-8")
        result, reached = self.prebuild(PRIVACY_CHECK_RANGE="origin/main..HEAD")
        self.assert_blocked_before_pake(result, reached)


class PublicAdministratorTests(unittest.TestCase):
    # Synthetic public login; no private configuration values belong in fixtures.
    LOGIN = "public-admin"
    REFERENCES = {
        ".github/CODEOWNERS": "/docs/SUPER_RULES.md @public-admin\n",
        "CLAUDE.md": "GitHub issue and explicit approval from administrator `public-admin` in that issue before editing or opening a PR.\n",
        "docs/README.md": "file require explicit approval from administrator `public-admin` in a GitHub issue before editing or opening a linked PR.\n",
        "docs/SUPER_RULES.md": (
            "   Wait for administrator `public-admin` to explicitly approve the proposed change in that issue. Only after that approval\n"
            "   open the issue and wait for `public-admin`'s explicit approval before proceeding.\n"
        ),
    }

    def setUp(self):
        PrivacyCheckIntegrationTests.setUp(self)
        for path, text in self.REFERENCES.items():
            target = self.repo / path
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(text, encoding="utf-8")
        self.git("add", *self.REFERENCES)
        self.git("commit", "-qm", "Publish governance references")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.config = self.home / ".config/persona/config.json"
        self.config.parent.mkdir(parents=True)
        self.write_config()

    def write_config(self, first_name=LOGIN, extra=None):
        config = {"app_store": {"external": {"review": {"first_name": first_name}},
                                "testers": [{"first_name": first_name}]}}
        if extra:
            config.update(extra)
        self.config.write_text(json.dumps(config), encoding="utf-8")

    run_command = PrivacyCheckIntegrationTests.run_command
    git = PrivacyCheckIntegrationTests.git
    scan = PrivacyCheckIntegrationTests.scan

    def assert_private(self, result, path=None):
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("private value", result.stdout)
        if path:
            self.assertIn(path + ":", result.stdout)
        self.assertNotIn(self.LOGIN, result.stdout + result.stderr)

    def test_exact_published_references_allow_full_staged_range_and_commit(self):
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        for path, text in self.REFERENCES.items():
            # Line numbers are not authority; exact governance text and path are.
            (self.repo / path).write_text("\n" + text, encoding="utf-8")
        self.git("add", *self.REFERENCES)
        result = self.scan("--staged")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.git("commit", "-qm", "Add governance spacing")  # Real pre-commit and commit-msg hooks.
        result = self.scan("--range", "origin/main..HEAD")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_missing_published_evidence_reproduces_all_five_hits(self):
        self.git("update-ref", "-d", "refs/remotes/origin/main")
        result = self.scan()
        self.assert_private(result)
        self.assertIn("5 hit(s)", result.stderr)
        for path in self.REFERENCES:
            self.assertIn(path + ":", result.stdout)

    def test_worktree_and_index_cannot_publish_their_own_new_login(self):
        new_login = "new-admin"
        self.write_config(new_login)
        for path, text in self.REFERENCES.items():
            (self.repo / path).write_text(text.replace(self.LOGIN, new_login), encoding="utf-8")
        self.git("add", *self.REFERENCES)
        for args in ((), ("--staged",)):
            with self.subTest(args=args):
                result = self.scan(*args)
                self.assert_private(result)
                self.assertIn("5 hit(s)", result.stderr)
                self.assertNotIn(new_login, result.stdout + result.stderr)

    def test_true_private_first_name_remains_blocked_in_every_governance_path(self):
        private_name = "PrivatePerson"
        self.write_config(private_name)
        for path, text in self.REFERENCES.items():
            (self.repo / path).write_text(text.replace(self.LOGIN, private_name), encoding="utf-8")
        result = self.scan()
        self.assert_private(result)
        self.assertIn("5 hit(s)", result.stderr)
        self.assertNotIn(private_name, result.stdout + result.stderr)

    def test_same_login_leaks_outside_exact_published_lines_are_blocked(self):
        for path, text in self.REFERENCES.items():
            with self.subTest(path=path):
                target = self.repo / path
                for changed in (text + "Private contact: " + self.LOGIN + "\n",
                                text.splitlines()[0] + " " + self.LOGIN + "\n",
                                text.upper()):
                    target.write_text(changed, encoding="utf-8")
                    self.assert_private(self.scan(), path)
                target.write_text(text, encoding="utf-8")
        # Even an exact approved line does not gain authority in an unrelated file.
        (self.repo / "notes.txt").write_text(self.REFERENCES["CLAUDE.md"], encoding="utf-8")
        self.git("add", "notes.txt")
        self.assert_private(self.scan(), "notes.txt")

    def test_other_config_and_explicit_word_sources_override_public_first_name(self):
        for extra in ({"machines": [{"id": self.LOGIN}]}, {"last_name": self.LOGIN}):
            with self.subTest(extra=extra):
                self.write_config(extra=extra)
                self.assert_private(self.scan())
        self.write_config()
        listed = self.home / ".config/persona/private-words.txt"
        for value in (self.LOGIN, self.LOGIN.upper()):
            with self.subTest(value=value):
                listed.write_text(value + "\n", encoding="utf-8")
                self.assert_private(self.scan())

    def test_other_private_words_on_an_authorized_line_are_not_hidden(self):
        self.write_config(extra={"last_name": "administrator"})
        result = self.scan()
        self.assert_private(result, "CLAUDE.md")
        self.assertIn("config last_name", result.stdout)
        self.assertNotIn("first_name", result.stdout)

    def test_only_published_template_lines_are_authorized(self):
        (self.repo / "CLAUDE.md").write_text("Unrelated published text.\n", encoding="utf-8")
        self.git("-c", "core.hooksPath=", "commit", "-qam", "Remove one reference")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        (self.repo / "CLAUDE.md").write_text(self.REFERENCES["CLAUDE.md"], encoding="utf-8")
        self.assert_private(self.scan(), "CLAUDE.md")

    def test_messages_paths_and_range_snapshots_remain_private(self):
        message = self.repo / ".git/test-message"
        message.write_text(self.REFERENCES["CLAUDE.md"], encoding="utf-8")
        self.assert_private(self.scan("--message", str(message)), "commit message")
        target = self.repo / (self.LOGIN + ".txt")
        target.write_text("No personal content.\n", encoding="utf-8")
        self.git("add", target.name)
        result = self.scan("--staged")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(":path: private value", result.stdout)
        self.git("-c", "core.hooksPath=", "commit", "-qm", "Test " + self.LOGIN)
        target.unlink()  # Range mode must read the committed path, not this safe worktree.
        result = self.scan("--range", "origin/main..HEAD")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(":path: private value", result.stdout)
        self.assertIn(" message:", result.stdout)

    def test_staged_and_range_content_cannot_use_safe_worktree_as_authority(self):
        target = self.repo / "CLAUDE.md"
        target.write_text(self.REFERENCES["CLAUDE.md"] + "Private contact: " + self.LOGIN + "\n", encoding="utf-8")
        self.git("add", "CLAUDE.md")
        target.write_text(self.REFERENCES["CLAUDE.md"], encoding="utf-8")
        self.assert_private(self.scan("--staged"), "CLAUDE.md")
        self.git("-c", "core.hooksPath=", "commit", "-qm", "Test private reference")
        self.assert_private(self.scan("--range", "origin/main..HEAD"), "CLAUDE.md")
        self.assertEqual(self.scan().returncode, 0)

    def test_symlink_text_cannot_become_an_authorized_governance_reference(self):
        target = self.repo / "CLAUDE.md"
        target.unlink()
        target.symlink_to(self.REFERENCES["CLAUDE.md"].rstrip("\n"))
        self.assert_private(self.scan(), "CLAUDE.md")
        self.git("add", "CLAUDE.md")
        self.assert_private(self.scan("--staged"), "CLAUDE.md")
        self.git("-c", "core.hooksPath=", "commit", "-qm", "Test reference symlink")
        target.unlink()
        target.write_text(self.REFERENCES["CLAUDE.md"], encoding="utf-8")
        self.assert_private(self.scan("--range", "origin/main..HEAD"), "CLAUDE.md")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        # Even a published symlink is not prose authority for the regular worktree file.
        self.assert_private(self.scan(), "CLAUDE.md")

    def test_ambiguous_published_owner_does_not_authorize_any_reference(self):
        target = self.repo / ".github/CODEOWNERS"
        target.write_text(self.REFERENCES[".github/CODEOWNERS"].rstrip("\n") + " @another-admin\n", encoding="utf-8")
        self.git("-c", "core.hooksPath=", "commit", "-qam", "Test multiple owners")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.assert_private(self.scan())

    def test_reference_line_among_the_generated_owner_block_still_authorizes(self):
        target = self.repo / ".github/CODEOWNERS"
        target.write_text(self.REFERENCES[".github/CODEOWNERS"]
                          + "# BEGIN persona-core (generated from schema/core-paths.txt by scripts/hooks/codeowners.py; do not edit)\n"
                          + "/.github/CODEOWNERS @reviewer-one\n"
                          + "/server/ @reviewer-one @reviewer-two\n"
                          + "# END persona-core\n", encoding="utf-8")
        self.git("-c", "core.hooksPath=", "commit", "-qam", "Test generated owner block")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_two_published_reference_lines_authorize_nothing(self):
        target = self.repo / ".github/CODEOWNERS"
        target.write_text(self.REFERENCES[".github/CODEOWNERS"] + "/docs/SUPER_RULES.md @another-admin\n", encoding="utf-8")
        self.git("-c", "core.hooksPath=", "commit", "-qam", "Test conflicting reference lines")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.assert_private(self.scan())

    def test_unreadable_published_evidence_fails_closed(self):
        errors = (OSError("unavailable"), subprocess.CalledProcessError(1, "git"),
                  subprocess.TimeoutExpired("git", 10))
        for error in errors:
            with self.subTest(error=type(error).__name__), patch.object(pc.subprocess, "run", side_effect=error):
                self.assertEqual(pc.public_admin_lines(), {})


class WhatGitRecordsTests(unittest.TestCase):
    """Every mode reads what git records: a symlink's link text (never the file it points to), a type change, and a
    tracked file missing from the worktree (sparse checkout, deleted but not staged)."""

    run_command = PrivacyCheckIntegrationTests.run_command
    git = PrivacyCheckIntegrationTests.git
    scan = PrivacyCheckIntegrationTests.scan
    HIT = "private value (9 chars) from private-words.txt"

    def setUp(self):
        PrivacyCheckIntegrationTests.setUp(self)
        words = self.home / ".config/persona/private-words.txt"
        words.parent.mkdir(parents=True)
        words.write_text("secretbox\n", encoding="utf-8")
        (self.repo / "link.md").write_text("a plain note\n", encoding="utf-8")
        self.git("add", "link.md")
        self.git("commit", "-q", "--no-verify", "-m", "base")
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")

    def assert_hit(self, result, where):
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("%s: %s" % (where, self.HIT), result.stdout)
        self.assertNotIn("secretbox", result.stdout + result.stderr)  # the kind and origin, never the value

    def test_a_file_turned_into_a_symlink_is_scanned_by_staged_and_range(self):
        (self.repo / "link.md").unlink()
        os.symlink("/srv/secretbox/notes", self.repo / "link.md")
        self.git("add", "link.md")
        self.assertIn("T\tlink.md", self.git("diff", "--cached", "--name-status").stdout)
        self.assert_hit(self.scan("--staged"), "link.md:1")
        self.git("commit", "-q", "--no-verify", "-m", "link")
        self.assert_hit(self.scan("--range", "origin/main..HEAD"), "link.md:1")

    def test_tracked_scan_reads_the_link_text(self):
        os.symlink("/srv/secretbox/other", self.repo / "new-link")
        self.git("add", "new-link")
        self.assert_hit(self.scan(), "new-link:1")

    def test_tracked_scan_does_not_read_the_file_a_link_points_to(self):
        (self.root / "outside.md").write_text("runs on secretbox\n", encoding="utf-8")
        os.symlink("../outside.md", self.repo / "out-link")
        self.git("add", "out-link")
        result = self.scan()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_tracked_scan_reads_files_missing_from_the_worktree(self):
        (self.repo / "docs").mkdir()
        (self.repo / "docs/note.md").write_text("runs on secretbox\n", encoding="utf-8")
        (self.repo / "gone.md").write_text("tested on secretbox\n", encoding="utf-8")
        self.git("add", "docs/note.md", "gone.md")
        self.git("commit", "-q", "--no-verify", "-m", "notes")
        self.git("sparse-checkout", "set", "--no-cone", "/scripts/", "/config.example.json", "/link.md", "/gone.md")
        (self.repo / "gone.md").unlink()  # deleted, not staged: the index still records it
        self.assertFalse((self.repo / "docs/note.md").exists())
        result = self.scan()
        self.assert_hit(result, "docs/note.md:1")
        self.assertIn("gone.md:1: " + self.HIT, result.stdout)


class RangeAndPushTests(unittest.TestCase):
    """--range scans what a branch adds on top of its base (and its messages); pre-push runs it on pushed commits."""

    # The integration tests' temporary repository and helpers, without running their tests again.
    run_command = PrivacyCheckIntegrationTests.run_command
    git = PrivacyCheckIntegrationTests.git
    scan = PrivacyCheckIntegrationTests.scan

    def setUp(self):
        PrivacyCheckIntegrationTests.setUp(self)
        words = self.home / ".config/persona/private-words.txt"
        words.parent.mkdir(parents=True)
        words.write_text("secretbox\n", encoding="utf-8")
        (self.repo / "old.md").write_text("an old note about secretbox\n", encoding="utf-8")  # on master already: not this branch's doing
        self.git("add", "old.md")
        self.git("commit", "-q", "--no-verify", "-m", "base")
        self.git("branch", "-M", "master")
        self.git("update-ref", "refs/remotes/origin/master", "HEAD")
        self.git("checkout", "-q", "-b", "topic")

    def commit(self, name, text, message="change"):
        (self.repo / name).write_text(text, encoding="utf-8")
        self.git("add", name)
        self.git("commit", "-q", "--no-verify", "-m", message)

    def test_range_scans_only_what_the_branch_changes(self):
        self.commit("clean.md", "nothing private here\n")
        result = self.scan("--range", "origin/master..HEAD")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.commit("new.md", "runs on secretbox\n")
        result = self.scan("--range", "origin/master..HEAD")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("new.md:1: private value", result.stdout)
        self.assertNotIn("old.md", result.stdout)
        self.assertNotIn("secretbox", result.stdout + result.stderr)

    def test_range_reads_the_head_not_the_worktree(self):
        self.commit("new.md", "runs on secretbox\n")
        (self.repo / "new.md").write_text("fixed locally, not committed\n", encoding="utf-8")
        self.assertNotEqual(self.scan("--range", "origin/master..HEAD").returncode, 0)

    def test_unstaged_and_staged_cover_separate_parts_of_the_worktree(self):
        with (self.repo / "old.md").open("a", encoding="utf-8") as source:
            source.write("another secretbox line\n")
        result = self.scan("--unstaged")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("old.md:2: private value", result.stdout)
        self.assertNotIn("old.md:1:", result.stdout)
        self.git("add", "old.md")
        self.assertEqual(self.scan("--unstaged").returncode, 0)
        staged = self.scan("--staged")
        self.assertNotEqual(staged.returncode, 0)
        self.assertIn("old.md:2: private value", staged.stdout)
        self.assertNotIn("old.md:1:", staged.stdout)

    def test_range_scans_commit_messages(self):
        self.commit("clean.md", "nothing private here\n", message="tested on secretbox")
        result = self.scan("--range", "origin/master..HEAD")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("message:1: private value", result.stdout)

    def test_range_reads_every_changed_file_and_message_of_several_commits(self):
        (self.repo / "docs/sub dir").mkdir(parents=True)
        self.commit("a.md", "one\nsecretbox two\n", message="first")
        self.commit("docs/sub dir/b.md", "clean\n", message="second, tried on secretbox")
        self.commit("fixed.md", "secretbox\n", message="third")
        self.commit("fixed.md", "fixed\n", message="fourth")
        self.commit("gone.md", "secretbox\n", message="fifth")
        self.git("rm", "-q", "gone.md")
        self.git("commit", "-q", "--no-verify", "-m", "sixth\n\nbody line on secretbox")
        (self.repo / "bin.dat").write_bytes(b"\0secretbox\n")
        self.commit("docs/sub dir/c.md", "x\n\nsecretbox at " + PRIVATE_IP + "\n", message="seventh")
        self.git("add", "bin.dat")
        self.git("commit", "-q", "--no-verify", "-m", "eighth")
        self.commit("old.md", "an old note\nstill secretbox\n", message="ninth")
        commits = {self.git("rev-parse", "HEAD~%d" % n).stdout.strip()[:9]: n for n in range(9)}
        result = self.scan("--range", "origin/master..HEAD")
        self.assertNotEqual(result.returncode, 0)
        flagged = [(commits[c], line) for c, line in
                   (re.match(r"commit (\w+) message:(\d+)", l).groups() for l in result.stdout.splitlines()
                    if l.startswith("commit "))]
        self.assertEqual(flagged, [(3, "3"), (7, "1")])  # the sixth and second commits, newest first
        files = sorted(l for l in result.stdout.splitlines() if not l.startswith("commit "))
        self.assertEqual(files, ["a.md:2: private value (9 chars) from private-words.txt",
                                 "docs/sub dir/c.md:3: private value (9 chars) from private-words.txt",
                                 "old.md:2: private value (9 chars) from private-words.txt"])
        self.assertIn("5 hit(s)", result.stderr)

    def test_range_reads_every_message_with_one_git_log(self):
        self.commit("one.md", "1\n", message="first\n\nwith a body")
        self.commit("two.md", "2\n", message="second")
        base = self.git("rev-parse", "origin/master").stdout.strip()
        head = self.git("rev-parse", "HEAD").stdout.strip()
        with patch.object(pc, "ROOT", str(self.repo)):
            with patch.object(pc.subprocess, "run", wraps=subprocess.run) as run:
                messages = pc.commit_messages(base, head)
            self.assertEqual(run.call_count, 1)
            self.assertEqual(pc.commit_messages(head, head), [])
        self.assertEqual(messages, [(head, "second\n"), (self.git("rev-parse", "HEAD~1").stdout.strip(), "first\n\nwith a body\n")])

    def test_range_fails_closed_on_unexpected_git_log_output(self):
        for output in (b"not-an-oid\0message\0", b"%s\0message" % (b"a" * 40), b"%s\0" % (b"a" * 40)):
            with self.subTest(output=output), patch.object(pc, "git", return_value=output):
                with self.assertRaises(ValueError):
                    pc.commit_messages("base", "head")
        with patch.object(pc, "commit_messages", side_effect=ValueError("broken log")), \
                patch.object(pc, "term_sources", return_value=({}, set(), set())), \
                patch.object(pc, "module_paths", return_value=None), patch.object(pc, "commit_range", return_value=("b", "h")), \
                patch.object(pc, "git", return_value=b""), patch.object(sys, "argv", ["privacy_check", "--range", "b..h"]):
            with self.assertRaisesRegex(SystemExit, "scan did not complete"):
                pc.main()

    def test_range_wants_two_ends(self):
        self.assertNotEqual(self.scan("--range", "HEAD").returncode, 0)

    def push_to(self, remote):
        return self.run_command("git", "push", "-q", str(remote), "topic")

    def test_pre_push_refuses_private_values_and_lets_clean_pushes_through(self):
        remote = self.root / "remote.git"
        self.run_command("git", "init", "-q", "--bare", str(remote))
        self.commit("clean.md", "nothing private here\n")
        result = self.push_to(remote)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.commit("new.md", "runs on secretbox\n")
        result = self.push_to(remote)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("pre-push: refused", result.stderr)
        self.assertNotIn("secretbox", result.stdout + result.stderr)

    def test_pre_push_scans_first_push_against_origin_head(self):
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
        remote = self.root / "remote.git"
        self.run_command("git", "init", "-q", "--bare", str(remote))
        clean = self.push_to(remote)
        self.assertEqual(clean.returncode, 0, clean.stdout + clean.stderr)
        self.git("checkout", "-q", "-b", "private-topic")
        self.commit("new.md", "runs on secretbox\n")
        # A stale legacy ref must not override the tracked default branch.
        self.git("update-ref", "refs/remotes/origin/master", "HEAD")
        result = self.run_command("git", "push", "-q", str(remote), "private-topic")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("pre-push: refused", result.stderr)
        self.assertNotIn("secretbox", result.stdout + result.stderr)
        self.assertNotEqual(self.run_command("git", "--git-dir", str(remote), "rev-parse", "--verify",
                                            "refs/heads/private-topic").returncode, 0)

    def test_pre_push_scans_main_without_origin_head(self):
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        self.git("update-ref", "-d", "refs/remotes/origin/master")
        remote = self.root / "remote.git"
        self.run_command("git", "init", "-q", "--bare", str(remote))
        self.commit("new.md", "runs on secretbox\n")
        result = self.push_to(remote)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("pre-push: refused", result.stderr)

    def test_pre_push_falls_back_to_existing_remote_ref(self):
        self.git("update-ref", "-d", "refs/remotes/origin/master")
        remote = self.root / "remote.git"
        self.run_command("git", "init", "-q", "--bare", str(remote))
        self.git("push", "--no-verify", "-q", str(remote), "topic")
        self.commit("clean.md", "nothing private here\n")
        result = self.push_to(remote)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.commit("new.md", "runs on secretbox\n")
        result = self.push_to(remote)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("pre-push: refused", result.stderr)
        deleted = self.run_command("git", "push", "-q", str(remote), ":topic")
        self.assertEqual(deleted.returncode, 0, deleted.stdout + deleted.stderr)

    def test_pre_push_refuses_new_branch_without_a_scan_base(self):
        self.git("update-ref", "-d", "refs/remotes/origin/master")
        remote = self.root / "remote.git"
        self.run_command("git", "init", "-q", "--bare", str(remote))
        result = self.push_to(remote)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("cannot find a scan base", result.stderr)

    def orphan(self, branch, text, message="screenshots"):
        """A one-commit branch holding only shot.md, sharing no history with the others (a PR's screenshot branch)."""
        blob = subprocess.run(["git", "hash-object", "-w", "--stdin"], input=text, cwd=self.repo, env=self.env,
                              capture_output=True, encoding="utf-8", check=True).stdout.strip()
        tree = subprocess.run(["git", "mktree"], input="100644 blob %s\tshot.md\n" % blob, cwd=self.repo, env=self.env,
                              capture_output=True, encoding="utf-8", check=True).stdout.strip()
        commit = self.git("commit-tree", tree, "-m", message).stdout.strip()
        self.git("update-ref", "refs/heads/" + branch, commit)
        return commit

    def assert_refused_cleanly(self, result, ref):
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("pre-push: refused %s;" % ref, result.stderr)
        self.assertIn('docs/operations/testing.md, "Privacy scan"', result.stderr)
        self.assertNotIn("Traceback", result.stdout + result.stderr)
        self.assertNotIn("secretbox", result.stdout + result.stderr)

    def test_pre_push_skips_a_stale_origin_head_from_another_history(self):
        # A clone from before a history rewrite: origin/HEAD still names the old master, origin/main the new history.
        self.git("update-ref", "refs/remotes/origin/main", "HEAD")
        old = self.git("commit-tree", "HEAD^{tree}", "-m", "old history").stdout.strip()
        self.git("update-ref", "refs/remotes/origin/master", old)
        self.git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/master")
        remote = self.root / "remote.git"
        self.run_command("git", "init", "-q", "--bare", str(remote))
        self.commit("clean.md", "nothing private here\n")
        result = self.push_to(remote)  # against origin/main: old.md is main's, not this branch's
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.commit("new.md", "runs on secretbox\n")
        result = self.push_to(remote)
        self.assert_refused_cleanly(result, "refs/heads/topic")
        self.assertIn("new.md:1: private value", result.stderr)
        self.assertNotIn("old.md", result.stderr)

    def test_pre_push_scans_an_orphan_branch_whole(self):
        remote = self.root / "remote.git"
        self.run_command("git", "init", "-q", "--bare", str(remote))
        self.orphan("shots", "a clean picture\n")
        result = self.run_command("git", "push", "-q", str(remote), "shots")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        for branch, text, message, hit in (("shots-file", "taken on secretbox\n", "screenshots", "shot.md:1"),
                                           ("shots-message", "clean\n", "taken on secretbox", " message:1")):
            with self.subTest(branch=branch):
                self.orphan(branch, text, message)
                result = self.run_command("git", "push", "-q", str(remote), branch)
                self.assert_refused_cleanly(result, "refs/heads/" + branch)
                self.assertIn(hit + ": private value", result.stderr)

    SHOTS_HINT = ('pre-push: refused %s: screenshots never get a branch of their own; show them in the PR '
                  '(docs/operations/collaboration.md, "Screenshots in PRs")')

    def remote_has(self, remote, ref):
        return self.run_command("git", "--git-dir", str(remote), "rev-parse", "--verify", "-q", ref).returncode == 0

    def test_pre_push_refuses_screenshot_branches_with_one_line(self):
        remote = self.root / "remote.git"
        self.run_command("git", "init", "-q", "--bare", str(remote))
        self.commit("clean.md", "nothing private here\n")
        self.orphan("shots", "a clean picture\n")
        for source, ref in (("shots", "refs/heads/artifacts/12-screenshots"), ("shots", "refs/heads/pr-assets/12"),
                            ("topic", "refs/heads/pr-assets/12/dark"), ("topic", "refs/heads/artifacts/x")):
            with self.subTest(ref=ref):
                result = self.run_command("git", "push", "-q", str(remote), "%s:%s" % (source, ref))
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual([l for l in result.stderr.splitlines() if l.startswith("pre-push:")],
                                 [self.SHOTS_HINT % ref])
                self.assertFalse(self.remote_has(remote, ref))
        # One screenshot branch fails the whole push, without the privacy line for the clean branch beside it.
        result = self.run_command("git", "push", "-q", str(remote), "topic", "shots:refs/heads/pr-assets/13")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual([l for l in result.stderr.splitlines() if l.startswith("pre-push:")],
                         [self.SHOTS_HINT % "refs/heads/pr-assets/13"])
        self.assertFalse(self.remote_has(remote, "refs/heads/topic"))

    def test_pre_push_lets_other_branches_and_screenshot_branch_deletions_through(self):
        remote = self.root / "remote.git"
        self.run_command("git", "init", "-q", "--bare", str(remote))
        self.commit("clean.md", "nothing private here\n")
        for ref in ("refs/heads/fix/12-pr-assets", "refs/heads/docs/artifacts/12", "refs/heads/artifacts"):
            with self.subTest(ref=ref):
                result = self.run_command("git", "push", "-q", str(remote), "topic:" + ref)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertTrue(self.remote_has(remote, ref))
        self.git("push", "--no-verify", "-q", str(remote), "topic:refs/heads/pr-assets/12")  # one made before the rule
        result = self.run_command("git", "push", "-q", str(remote), ":refs/heads/pr-assets/12")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertFalse(self.remote_has(remote, "refs/heads/pr-assets/12"))

    def test_range_with_unrelated_ends_scans_the_whole_head(self):
        self.orphan("shots", "a clean picture\n", message="clean")
        self.assertEqual(self.scan("--range", "HEAD..shots").returncode, 0)
        result = self.scan("--range", "shots..HEAD")  # every file of HEAD, old.md included
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("old.md:1: private value", result.stdout)
        self.orphan("shots", "clean\n", message="fix\n\ntaken on secretbox")
        self.assertIn(" message:3: private value", self.scan("--range", "HEAD..shots").stdout)
        for args in (("--range", "nosuch..HEAD"), ("--range",), ("--message", str(self.root / "missing.txt")),
                     ("--staged", "--commit-msg", str(self.root / "missing.txt"))):
            with self.subTest(args=args):
                result = self.scan(*args)
                self.assertNotEqual(result.returncode, 0)
                self.assertRegex(result.stderr, r"^privacy_check: [^\n]*\n$")


class StagedScanTestBase(unittest.TestCase):
    """Shared temporary repository and assertions for staged line-scope tests."""

    run_command = PrivacyCheckIntegrationTests.run_command
    git = PrivacyCheckIntegrationTests.git
    scan = PrivacyCheckIntegrationTests.scan
    write_lock = PrivacyCheckIntegrationTests.write_lock
    HIT = "private value (9 chars) from private-words.txt"

    def setUp(self):
        PrivacyCheckIntegrationTests.setUp(self)
        words = self.home / ".config/persona/private-words.txt"
        words.parent.mkdir(parents=True)
        words.write_text("secretbox\n", encoding="utf-8")
        (self.repo / "shared.md").write_text("first line\nsecond line\nthird line\n", encoding="utf-8")
        (self.repo / "plain.md").write_text("a plain note\n", encoding="utf-8")
        self.git("add", "shared.md", "plain.md")
        self.git("commit", "-q", "--no-verify", "-m", "base")
        self.git("branch", "-M", "master")
        self.git("checkout", "-q", "-b", "topic")

    def commit(self, name, text, message="change"):
        (self.repo / name).write_text(text, encoding="utf-8")
        self.git("add", name)
        self.git("commit", "-q", "--no-verify", "-m", message)

    def assert_clean(self, result):
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("privacy_check: clean", result.stdout)

    def assert_hits(self, result, *where):
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(sorted(result.stdout.splitlines()), sorted("%s: %s" % (w, self.HIT) for w in where))
        # The kind and origin, never the value (a path hit names its file, which holds it).
        shown = [l for l in result.stdout.splitlines() if ":path: " not in l]
        self.assertNotIn("secretbox", "\n".join(shown) + result.stderr)


class MergeStagedTests(StagedScanTestBase):
    """--staged while a merge is being committed (#27805): what the merged branch recorded is its own business, so
    only what the merge commit adds is scanned, the lines new relative to every parent."""

    def upstream(self, name, text):
        """A commit on master, which the topic branch then merges."""
        self.git("checkout", "-q", "master")
        self.commit(name, text, message="upstream")
        self.git("checkout", "-q", "topic")

    def merge(self, conflict=False):
        result = self.run_command("git", "merge", "--no-commit", "--no-ff", "master")
        self.assertEqual(result.returncode != 0, conflict, result.stdout + result.stderr)
        self.assertTrue(self.git("rev-parse", "-q", "--verify", "MERGE_HEAD").stdout.strip())

    def test_a_file_the_merged_branch_brings_in_unchanged_passes(self):
        self.commit("mine.md", "my own clean change\n")
        self.upstream("upstream.md", "published upstream on secretbox\n")
        self.upstream("shared.md", "first line\nsecond line on secretbox\nthird line\n")
        self.merge()
        staged = self.git("diff", "--cached", "--name-only").stdout.split()
        self.assertEqual(sorted(staged), ["shared.md", "upstream.md"])  # what the old scan read whole
        self.assert_clean(self.scan("--staged"))
        # The real hook lets the merge commit through, and pre-push's range scan only reads the branch's own change.
        self.git("commit", "-q", "--no-edit")
        self.assert_clean(self.scan("--range", "master..HEAD"))

    def test_an_auto_merged_file_keeps_only_each_sides_lines(self):
        self.commit("shared.md", "first line, topic edit\nsecond line\nthird line\n")
        self.upstream("shared.md", "first line\nsecond line\nthird line on secretbox\n")
        self.merge()
        self.assertEqual((self.repo / "shared.md").read_text(encoding="utf-8"),
                         "first line, topic edit\nsecond line\nthird line on secretbox\n")
        self.assert_clean(self.scan("--staged"))

    def conflict(self):
        self.commit("shared.md", "first line\nsecond line, topic side\nthird line\n")
        self.upstream("shared.md", "first line\nsecond line, upstream side on secretbox\nthird line\n")
        self.merge(conflict=True)

    def test_a_resolution_that_keeps_the_merged_sides_value_passes(self):
        self.conflict()
        self.commit_resolution("first line\nsecond line, upstream side on secretbox\nsecond line, topic side\n"
                               "third line\n")
        self.assert_clean(self.scan("--staged"))

    def test_a_resolution_that_writes_a_new_value_fails(self):
        self.conflict()
        self.commit_resolution("first line\nsecond line, upstream side on secretbox\nresolved on secretbox too\n"
                               "third line\n")
        self.assert_hits(self.scan("--staged"), "shared.md:3")  # line 2 is the merged side's own
        # The real pre-commit hook refuses the merge commit.
        self.assertNotEqual(self.run_command("git", "commit", "-q", "--no-edit").returncode, 0)
        self.assertTrue(self.git("rev-parse", "-q", "--verify", "MERGE_HEAD").stdout.strip())

    def commit_resolution(self, text):
        (self.repo / "shared.md").write_text(text, encoding="utf-8")
        self.git("add", "shared.md")

    def test_a_file_changed_or_added_while_merging_fails(self):
        self.upstream("upstream.md", "published upstream on secretbox\n")
        self.merge()
        (self.repo / "plain.md").write_text("a plain note\nedited during the merge on secretbox\n", encoding="utf-8")
        (self.repo / "added.md").write_text("clean\nadded during the merge on secretbox\n", encoding="utf-8")
        (self.repo / "secretbox.md").write_text("clean text, listed name\n", encoding="utf-8")
        (self.repo / "upstream.md").write_text("published upstream on secretbox\nand secretbox again\n", encoding="utf-8")
        self.git("add", "plain.md", "added.md", "secretbox.md", "upstream.md")
        result = self.scan("--staged")
        self.assert_hits(result, "plain.md:2", "added.md:2", "secretbox.md:path", "upstream.md:2")

    def test_a_renamed_file_answers_only_for_its_new_lines(self):
        body = ["line %d of a longer note" % n for n in range(1, 11)]
        self.commit("long.md", "\n".join(body) + "\n")
        self.commit("long.md", "\n".join(body + ["topic addition"]) + "\n")
        self.git("checkout", "-q", "master")
        self.git("merge", "-q", "--ff-only", "topic~1")
        self.git("mv", "long.md", "moved.md")
        self.git("commit", "-q", "--no-verify", "-m", "upstream rename")
        self.commit("moved.md", "\n".join(["line 1 upstream on secretbox"] + body[1:]) + "\n", message="upstream edit")
        self.git("checkout", "-q", "topic")
        self.merge()
        self.assertEqual((self.repo / "moved.md").read_text(encoding="utf-8").splitlines()[-1], "topic addition")
        self.assert_clean(self.scan("--staged"))
        (self.repo / "moved.md").write_text((self.repo / "moved.md").read_text(encoding="utf-8") + "last line on secretbox\n", encoding="utf-8")
        self.git("add", "moved.md")
        self.assert_hits(self.scan("--staged"), "moved.md:12")

    def test_an_octopus_merge_skips_what_any_merged_branch_recorded(self):
        self.git("checkout", "-q", "-b", "other", "master")
        self.commit("other.md", "from another branch on secretbox\n")
        self.upstream("upstream.md", "published upstream on secretbox\n")
        result = self.run_command("git", "merge", "--no-commit", "--no-ff", "master", "other")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(len((self.repo / ".git/MERGE_HEAD").read_text(encoding="utf-8").split()), 2)
        self.assert_clean(self.scan("--staged"))
        (self.repo / "other.md").write_text("from another branch on secretbox\nplus secretbox\n", encoding="utf-8")
        self.git("add", "other.md")
        self.assert_hits(self.scan("--staged"), "other.md:2")

    def test_an_unreadable_merge_state_fails_closed(self):
        self.upstream("upstream.md", "clean\n")
        self.merge()
        (self.repo / ".git/MERGE_HEAD").write_text("not a commit\n", encoding="utf-8")
        result = self.scan("--staged")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("scan did not complete", result.stderr)


class MessageTests(unittest.TestCase):
    """--message reads text recorded as it is (merge-pr.sh: the PR's title and body); --commit-msg (the commit-msg hook)
    reads the lines `git commit` records out of the file it hands the hook."""

    run_command = PrivacyCheckIntegrationTests.run_command
    git = PrivacyCheckIntegrationTests.git
    scan = PrivacyCheckIntegrationTests.scan

    def setUp(self):
        PrivacyCheckIntegrationTests.setUp(self)
        self.git("rm", "-qf", "scripts/hooks/pre-commit")  # only commit-msg: the staged content is clean
        words = self.home / ".config/persona/private-words.txt"
        words.parent.mkdir(parents=True)
        words.write_text("secretbox\n", encoding="utf-8")
        (self.repo / "old.md").write_text("an old note about secretbox\n", encoding="utf-8")
        self.git("add", "old.md")
        self.git("commit", "-q", "--no-verify", "-m", "base")
        self.git("checkout", "-q", "-b", "secretbox-cleanup")  # the status comments name the branch
        (self.repo / "secretbox-notes.txt").write_text("untracked\n", encoding="utf-8")  # and untracked files
        (self.repo / "old.md").write_text("an old note\n", encoding="utf-8")  # takes the value out: `commit -v` shows it in its diff
        self.git("add", "old.md")
        # An editor that puts a title above what git wrote into the message file.
        self.editor = self.root / "editor.sh"
        self.editor.write_text('#!/bin/sh\n{ printf "%s\\n" "$TITLE"; cat "$1"; } > "$1.new" && mv "$1.new" "$1"\n', encoding="utf-8")
        self.editor.chmod(0o755)

    def commit(self, *args, title=None, editor=None):
        """git commit with the hook; with an editor when a title is given."""
        env = dict(self.env)
        if title is not None:
            env.update({"GIT_EDITOR": str(editor or self.editor), "TITLE": title})
        return self.run_command("git", "commit", "-q", *args, env=env)

    def assert_refused(self, result, where=None):
        output = result.stdout + result.stderr  # git sends a hook's output to stderr
        self.assertNotEqual(result.returncode, 0, output)
        self.assertRegex(output, r"commit message:%s: private value" % (r"\d+" if where is None else where))
        self.assertNotIn("secretbox", output)

    def assert_accepted(self, result, recorded=None):
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        if recorded is not None:
            self.assertEqual(self.git("log", "-1", "--format=%B").stdout.strip(), recorded)

    def test_message_checks_every_line_of_a_pr_body(self):
        body = self.root / "pr.txt"
        body.write_text("fix: a clean title\n\n## Summary on secretbox\n\n- clean\n", encoding="utf-8")
        self.assert_refused(self.scan("--message", str(body)), 3)

    def test_hook_checks_the_hash_lines_that_m_records(self):
        self.assert_refused(self.commit("-m", "fix: a clean title", "-m", "## Tested on secretbox"), 3)
        body = self.root / "message.txt"
        body.write_text("fix: a clean title\n\n# Tested on secretbox\n", encoding="utf-8")
        self.assert_refused(self.commit("-F", str(body)), 3)

    def test_hook_skips_what_git_drops_after_the_editor(self):
        self.assert_accepted(self.commit("-v", title="fix: a clean title"), "fix: a clean title")

    def test_hook_checks_what_the_editor_keeps(self):
        self.assert_refused(self.commit("-v", title="fix: tested on secretbox"), 1)

    def test_hook_follows_the_comment_string(self):
        # core.commentString is a synonym of core.commentChar; git uses the one set last, here ";".
        self.git("config", "core.commentChar", "%")
        self.git("config", "core.commentString", ";")
        self.assert_refused(self.commit("-v", title="## Tested on secretbox"), 1)
        self.assert_accepted(self.commit("-v", title="fix: a clean title"))

    def test_hook_follows_commit_cleanup(self):
        # whitespace: git records its comment block after the editor, which names the branch.
        self.git("config", "commit.cleanup", "whitespace")
        self.assert_refused(self.commit(title="fix: a clean title"))
        # strip: git drops the comment lines of -m too.
        self.git("config", "commit.cleanup", "strip")
        self.assert_accepted(self.commit("-m", "fix: a clean title", "-m", "# dropped on secretbox"), "fix: a clean title")

    def test_hook_splits_lines_as_git_does(self):
        # Git ends a line only at \n: what follows a \r stays in the recorded line, and with CRLF line ends the
        # scissors line ends nothing, so `commit -v` records the diff below it with the removed value.
        self.assert_refused(self.commit(title="fix: a clean title\r# tested on secretbox"), 1)
        crlf = self.root / "crlf-editor.sh"
        crlf.write_text('#!/bin/sh\n{ printf "%s\\n" "$TITLE"; cat "$1"; } | awk \'{ printf "%s\\r\\n", $0 }\' > "$1.new"'
                        ' && mv "$1.new" "$1"\n', encoding="utf-8")
        crlf.chmod(0o755)
        self.assert_refused(self.commit("-v", title="fix: a clean title", editor=crlf))


class GitBatchTests(unittest.TestCase):
    """Index/commit reads retain exact git-show bytes without one process per file."""

    run_command = PrivacyCheckIntegrationTests.run_command
    git = PrivacyCheckIntegrationTests.git

    def setUp(self):
        PrivacyCheckIntegrationTests.setUp(self)
        self.payloads = {"notes with spaces.md": b"first\nsecond\n", "empty.txt": b"",
                         "binary.dat": b"head\0body\xff\ntail", "odd\nname.md": b"linebreak filename\n"}
        for name, data in self.payloads.items():
            (self.repo / name).write_bytes(data)
        self.git("add", *self.payloads)
        self.git("commit", "-q", "--no-verify", "-m", "batch fixture")

    def test_exact_index_and_commit_bytes_even_when_worktree_changes(self):
        for prefix in (":", "HEAD:"):
            with self.subTest(prefix=prefix), patch.object(pc, "ROOT", str(self.repo)):
                for name in self.payloads:
                    (self.repo / name).write_bytes(b"worktree changed\n")
                actual = pc.git_file_data(list(self.payloads) + ["missing.txt"], prefix)
                self.assertEqual(actual, self.payloads)
                for name, expected in actual.items():
                    self.assertEqual(pc.git("show", prefix + name), expected)

    def test_regular_paths_use_one_git_process(self):
        names = [name for name in self.payloads if "\n" not in name]
        with patch.object(pc, "ROOT", str(self.repo)), patch.object(pc.subprocess, "run", wraps=subprocess.run) as run:
            self.assertEqual(pc.git_file_data(names, "HEAD:"), {name: self.payloads[name] for name in names})
        # Git before 2.36 refuses -z first and is asked again one per line (#3224): still not one process per file
        takes_z = subprocess.run(["git", "cat-file", "--batch", "-z"], cwd=self.repo, input=b"", capture_output=True).returncode != 129
        self.assertEqual(run.call_count, 1 if takes_z else 2)
        self.assertIn("--batch", run.call_args.args[0])
        self.assertEqual(run.call_args.kwargs["timeout"], 120)

    def old_git_path(self):
        """A PATH whose git refuses `cat-file -z` as Git before 2.36 does (exit 129) and is the real Git otherwise."""
        real = shutil.which("git")
        stand_in = self.root / "old-git"
        stand_in.mkdir()
        script = stand_in / "git"
        script.write_text("#!/bin/sh\ncat=\nfor a in \"$@\"; do\n  [ \"$a\" = cat-file ] && cat=1\n"
                          "  if [ -n \"$cat\" ] && [ \"$a\" = -z ]; then echo \"error: unknown switch \\`z'\" >&2; exit 129; fi\n"
                          f"done\nexec '{real}' \"$@\"\n", encoding="utf-8")
        script.chmod(0o755)
        return str(stand_in) + os.pathsep + os.environ.get("PATH", "")

    def test_git_without_cat_file_z_reads_the_same_objects(self):
        # #3224: Git 2.30 (Debian 11) has no -z for cat-file; the requests go one per line instead
        names = [name for name in self.payloads if "\n" not in name]
        sent = []
        real_run = subprocess.run

        def capture_run(*args, **kwargs):
            if kwargs.get("stdin") is not None and hasattr(kwargs["stdin"], "read"):
                pos = kwargs["stdin"].tell()
                sent.append(kwargs["stdin"].read())
                kwargs["stdin"].seek(pos)
            elif "input" in kwargs:
                sent.append(kwargs["input"])
            return real_run(*args, **kwargs)

        with patch.dict(os.environ, {"PATH": self.old_git_path()}), patch.object(pc, "ROOT", str(self.repo)), \
                patch.object(pc.subprocess, "run", side_effect=capture_run) as run:
            for prefix in (":", "HEAD:"):
                with self.subTest(prefix=prefix):
                    self.assertEqual(pc.git_file_data(list(self.payloads) + ["missing.txt"], prefix), self.payloads)
        batches = [c.args[0] for c in run.call_args_list if "cat-file" in c.args[0]]
        self.assertEqual(batches, [["git", "-C", str(self.repo), "cat-file", "--batch", "-z"],
                                   ["git", "-C", str(self.repo), "cat-file", "--batch"]] * 2)
        self.assertEqual(sent[1], b"".join(b":" + n.encode() + b"\n" for n in names + ["missing.txt"]))

    def test_large_batch_over_pipe_buffer_does_not_deadlock(self):
        # Requests > 64 KB paired with > 256 KB stdout output would block when fed via a pipe instead of a temp file.
        big_a = b"a" * (128 * 1024)
        big_b = b"b" * (128 * 1024)
        (self.repo / "big-a.txt").write_bytes(big_a)
        (self.repo / "big-b.txt").write_bytes(big_b)
        self.git("add", "big-a.txt", "big-b.txt")
        self.git("commit", "-q", "--no-verify", "-m", "large batch blobs")
        missing = [f"missing-entry-{i:04d}-" + ("x" * 70) + ".txt" for i in range(1200)]
        with patch.object(pc, "ROOT", str(self.repo)):
            got = pc.git_file_data(["big-a.txt"] + missing + ["big-b.txt"], "HEAD:")
        self.assertEqual(got, {"big-a.txt": big_a, "big-b.txt": big_b})

    def test_commit_and_merge_scans_complete_with_git_without_cat_file_z(self):
        # the pre-commit hook's --staged scan and merge-pr.sh's --range scan both read the objects in one batch
        env = dict(self.env, PATH=self.old_git_path())
        (self.repo / "next.md").write_text("next\n", encoding="utf-8")
        self.git("add", "next.md")
        for args in (("--staged",), ("--range", "HEAD~1..HEAD")):
            if args[0] == "--range":
                self.git("commit", "-q", "--no-verify", "-m", "next")
            with self.subTest(args=args):
                result = self.run_command(sys.executable, str(self.repo / "scripts/privacy_check.py"), *args, env=env)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertIn("privacy_check: clean", result.stdout + result.stderr)

    def test_other_batch_failures_are_not_retried(self):
        failed = subprocess.CalledProcessError(128, ["git"], stderr=b"fatal: not a git repository")
        with patch.object(pc.subprocess, "run", side_effect=failed) as run:
            with self.assertRaises(subprocess.CalledProcessError):
                pc.git_file_data(["one.txt"], "HEAD:")
        self.assertEqual(run.call_count, 1)

    def test_truncated_or_invalid_batch_output_is_rejected(self):
        for output in (b"", b"invalid\n", b"oid blob 5\nabc\n", b"oid blob 0\nx", b"oid blob 0\n\nextra"):
            with self.subTest(output=output), patch.object(pc.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, output)):
                with self.assertRaises(ValueError):
                    pc.git_file_data(["one.txt"], "HEAD:")

    def test_main_fails_closed_if_batch_read_fails(self):
        with patch.object(pc, "git_file_data", side_effect=ValueError("broken batch")), \
                patch.object(pc, "term_sources", return_value=({}, set(), set())), patch.object(pc, "module_paths", return_value=None), \
                patch.object(pc, "git", return_value=b"one.txt\0"), patch.object(sys, "argv", ["privacy_check", "--staged"]):
            with self.assertRaisesRegex(SystemExit, "scan did not complete"):
                pc.main()


class URLTermTests(unittest.TestCase):
    def test_a_shared_host_keeps_the_path(self):
        self.assertEqual(pc.url_term("https://docs.google.com/document/d/abc123/edit?usp=sharing"),
                         "docs.google.com/document/d/abc123/edit")
        self.assertEqual(pc.url_term("https://docs.google.com/"), "")
        self.assertEqual(pc.url_term("https://DOCS.GOOGLE.COM/document/d/abc123/edit?usp=sharing"),
                         "docs.google.com/document/d/abc123/edit")
        self.assertEqual(pc.url_term("https://DOCS.GOOGLE.COM/"), "")
        self.assertEqual(pc.url_term("https://docs.google.com./document/d/abc123/"),
                         "docs.google.com/document/d/abc123")

    def test_an_own_host_is_the_host(self):
        self.assertEqual(pc.url_term("https://hub.example.test:18660/path"), "hub.example.test")
        self.assertEqual(pc.url_term("someone.github.io/privacy"), "someone.github.io")

    def test_userinfo_query_fragment_ipv6_and_compound_schemes_extract_host(self):
        self.assertEqual(pc.url_term("https://user:pass" + "@hub.example.test:8443/api"), "hub.example.test")
        self.assertEqual(pc.url_term("https://user" + "@hub.example.test/api"), "hub.example.test")
        self.assertEqual(pc.url_term("https://hub.example.test?token=abc"), "hub.example.test")
        self.assertEqual(pc.url_term("https://hub.example.test#section"), "hub.example.test")
        self.assertEqual(pc.url_term("https://[fd00::1]:8443/api"), "fd00::1")
        self.assertEqual(pc.url_term("git+https://code.example.test/org/repo"), "code.example.test")
        self.assertEqual(pc.url_term("//hub.example.test/api"), "hub.example.test")
        self.assertEqual(pc.url_term("https://[invalid/api"), "")


class ExtensionDirectoryRulesTests(unittest.TestCase):
    def test_extensions_still_reject_private_words_and_dsns(self):
        dsn = "https://" + "a1b2c3d4" * 4 + "@sentry.example.invalid"
        vendor = "open" + "-lark"
        hits = pc.problems(f"secret-word {dsn}/1 {vendor} {PRIVATE_IP} {PUBLIC_ATTRIBUTION_EMAIL}",
                           ["secret-word"], emails=False, allow_metadata=True,
                           banned_names=False, private_ips=False)
        self.assertEqual(hits, ["secret-word", dsn])

    def test_extension_commit_path_matching(self):
        for p in ("extensions/foo/main.go", "pluginkit/kit.go", "tools/go.mod",
                  "catalog/l10n.json", "scripts/extensions/ci.sh",
                  "schema/extension/author.schema.json"):
            self.assertTrue(pc.is_extension_commit_path(p), p)
        for p in ("server/main.go", "scripts/privacy_check.py", "schema/wire/ids.schema.json", "web/src/app.tsx"):
            self.assertFalse(pc.is_extension_commit_path(p), p)


class TestP0D2PrivacyCheckRelaxations(unittest.TestCase):
    def test_test_and_doc_paths_exempt_rfc1918_and_mock_emails_while_prod_flags(self):
        # Private test IP and mock email in *_test.go, testdata/, and docs/ should be exempt.
        vendor = "open" + "-lark"
        for path in ("server/internal/foo/bar_test.go", "server/internal/foo/testdata/sample.json", "docs/example.md"):
            self.assertEqual(pc.problems_for_path(path, "host = 10.1.2.3", [], allow_metadata=True), [])
            self.assertEqual(pc.problems_for_path(path, "from alice@acme.io", [], allow_metadata=True), [])
            # Redline: banned vendor names and private words still flag in core test/doc paths.
            self.assertEqual(pc.problems_for_path(path, vendor, [], allow_metadata=True), [vendor])
            self.assertEqual(pc.problems_for_path(path, "secret-token-word", ["secret-token-word"], allow_metadata=True),
                             ["secret-token-word"])
        # Redline: production code must still flag private IPs, real-domain emails, and DSNs.
        self.assertEqual(pc.problems_for_path("server/internal/foo/bar.go", "host = 10.1.2.3", [], allow_metadata=True), ["10.1.2.3"])
        self.assertEqual(pc.problems_for_path("server/internal/foo/bar.go", "from alice@acme.io", [], allow_metadata=True), ["alice@acme.io"])
        dsn = "https://" + ("0123456789abcdef" * 2) + "@sentry.example.com"
        self.assertEqual(pc.problems_for_path("server/internal/foo/bar_test.go", f"{dsn}/1", [], allow_metadata=True), [dsn])
        # Upstream extension-directory exemptions stay intact through problems_for_path while rejecting DSNs/private words.
        self.assertEqual(
            pc.problems_for_path("extensions/foo/main.go", f"secret-word {dsn}/1 {vendor} 10.1.2.3 alice@acme.io",
                                 ["secret-word"], emails=False, allow_metadata=True,
                                 banned_names=False, private_ips=False),
            ["secret-word", dsn],
        )

    def test_privacy_check_self_comment_does_not_flag_itself(self):
        # Comment inside scripts/privacy_check.py referencing an example private IP must not self-trigger (#36698).
        self.assertEqual(
            pc.problems_for_path("scripts/privacy_check.py", "# Example link-local or RFC1918 note: 10.20.30.40", [], allow_metadata=True),
            [],
        )


class ModulePathTests(unittest.TestCase):
    MODULES = ["github.com/acme/app-extensions/one", "github.com/acme/app", "github.com/acme/app-extensions/two",
               "github.com/Acme/App/sdk", "solo", "github.com/acme/app/server", "example.com/toy", "solo"]

    def module_paths(self, modules):
        with tempfile.TemporaryDirectory() as root:
            names = []
            for n, module in enumerate(modules):
                names.append("m%d/go.mod" % n)
                os.mkdir(os.path.join(root, "m%d" % n))
                Path(root, names[-1]).write_text("module %s\n" % module, encoding="utf-8")
            with patch.object(pc, "ROOT", root), patch.object(pc, "git", return_value="\0".join(names).encode()):
                return pc.module_paths()

    def test_each_prefix_is_one_branch_in_first_seen_order(self):
        prefixes = ["github.com/acme/app-extensions", "github.com/acme/app", "github.com/Acme/App", "solo",
                    "example.com/toy"]
        self.assertEqual(self.module_paths(self.MODULES).pattern, "|".join(map(re.escape, prefixes)))

    def test_strips_exactly_what_one_branch_per_module_did(self):
        texts = ['import "github.com/acme/app/server/internal"', "github.com/acme/app-extensions/one/pkg",
                 "GITHUB.COM/ACME/APP-EXTENSIONS and Github.com/acme/App", "github.com/acme/application",
                 "github.com/acme/app-extension", "solosolo example.com/toy example.com/other", "github.com/acme",
                 "github.com/github.com/acme/app/acme/app\nsolo\n", ""]
        # Both orders: the shorter of two overlapping prefixes first changes what gets stripped.
        for modules in (self.MODULES, self.MODULES[::-1]):
            every = re.compile("|".join(re.escape("/".join(m.split("/")[0:3])) for m in modules), re.I)
            deduplicated = self.module_paths(modules)
            for text in texts:
                with self.subTest(first=modules[0], text=text):
                    self.assertEqual(deduplicated.subn("", text), every.subn("", text))

    def test_no_modules(self):
        self.assertIsNone(self.module_paths([]))


class ParallelScanEquivalenceTests(unittest.TestCase):
    """Multi-process full-tree scan and fast anchored matchers match single-process scanning identically."""

    def test_fast_matchers_equal_reference_regexes(self):
        dsn_key = "0123456789abcdef" * 2
        dsn_sec = "fedcba9876543210" * 2
        samples = [
            f"https://{dsn_key}@sentry.example/1 and foo+https://{dsn_key}:{dsn_sec}@host.io/2",
            f"123https://{dsn_key}@not-boundary.example/1 _https://{dsn_key}@also-not.example/1",
            "contact alice.smith+tag@acme.io, bob@example.com, @invalid, foo@, a@b",
            f"mixed https://{dsn_key}@dsn.acme.io/1 and plain user@acme.io",
            "no markers here at all",
        ]
        for text in samples:
            with self.subTest(text=text):
                self.assertEqual(pc._fast_dsn_spans(text), [m.span() for m in pc.DSN.finditer(text)])
                self.assertEqual(
                    list(pc._fast_email_matches(text)),
                    [(m.start(), m.end(), m.group(0), m.group(1)) for m in pc.EMAIL.finditer(text)],
                )

    def test_parallel_and_single_worker_scans_produce_identical_ordered_hits(self):
        with tempfile.TemporaryDirectory(prefix="privacy-parallel-") as temp:
            root = Path(temp)
            files = []
            for i in range(60):
                name = f"src/file_{i:03d}.go"
                target = root / name
                target.parent.mkdir(parents=True, exist_ok=True)
                if i % 15 == 0:
                    target.write_text("package p\n// leaked secretbox here\n", encoding="utf-8")
                elif i % 15 == 5:
                    target.write_text(f"package p\nvar ip = \"{PRIVATE_IP}\"\n", encoding="utf-8")
                elif i % 15 == 10:
                    target.write_text("package p\nvar mail = \"dev@" + "acme.io\"\n", encoding="utf-8")
                else:
                    target.write_text("package p\nvar ok = 1\n", encoding="utf-8")
                files.append(name)
            sources = {"secretbox": ["private-words.txt"]}
            ctx = (str(root), ["secretbox"], set(), sources, {}, None, (), None, set(), {}, None, None, {})
            with patch.dict(os.environ, {"PERSONA_PRIVACY_JOBS": "1"}):
                single_bad, single_hits = pc._scan_files(files, ctx)
            with patch.dict(os.environ, {"PERSONA_PRIVACY_JOBS": "4"}), \
                    patch.dict(sys.modules, {pc.__name__: pc}):
                multi_bad, multi_hits = pc._scan_files(files, ctx)
            self.assertEqual(multi_bad, single_bad)
            self.assertEqual(multi_hits, single_hits)
            self.assertEqual(len(single_bad), 12)


if __name__ == "__main__":
    unittest.main()
