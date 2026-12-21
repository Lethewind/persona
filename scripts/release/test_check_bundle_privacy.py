from contextlib import redirect_stdout
import datetime
import gzip
import hashlib
import io
import ipaddress
import os
from pathlib import Path
import plistlib
import shutil
import stat
import struct
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch
import zipfile


sys.path.insert(0, str(Path(__file__).resolve().parent))
import check_bundle_privacy as cbp


DEPENDENCIES = {"golang.org/x/crypto", "tailscale.com", "github.com/tailscale/web-client-prebuilt"}
NETWORKS = tuple(ipaddress.ip_network((address, prefix)) for address, prefix in (
    (0x0A000000, 8), (0xAC100000, 12), (0xC0A80000, 16),
))
METADATA = str(ipaddress.ip_address(0xA9FEA9FE))
CONTACT = '<a href="mailto:support+webclient@' + 'tailscale.com" class="link">contact us</a>'
SSH_REQUEST = "ping@" + "openssh.com"
EMAIL = "person@" + "example.dev"
SSH_NAMES = (
    "aes128-gcm@" + "openssh.com",
    "aes256-gcm@" + "openssh.com",
    "curve25519-sha256@" + "libssh.org",
    "ecdsa-sha2-nistp256-cert-v01@" + "openssh.com",
    "ecdsa-sha2-nistp384-cert-v01@" + "openssh.com",
    "ecdsa-sha2-nistp521-cert-v01@" + "openssh.com",
    "ssh-ed25519-cert-v01@" + "openssh.com",
)
GO_SSH_NAMES = SSH_NAMES + tuple(name + "@" + "openssh.com" for name in (
    "chacha20-poly1305", "hmac-sha2-256-etm", "hmac-sha2-512-etm",
    "rsa-sha2-256-cert-v01", "rsa-sha2-512-cert-v01", "ssh-rsa-cert-v01", "ssh-dss-cert-v01",
    "sk-ssh-ed25519", "sk-ssh-ed25519-cert-v01", "sk-ecdsa-sha2-nistp256", "sk-ecdsa-sha2-nistp256-cert-v01",
    "kex-strict-c-v00", "kex-strict-s-v00", "ping", "auth-agent-req", "auth-agent",
    "direct-streamlocal", "forwarded-streamlocal", "streamlocal-forward", "cancel-streamlocal-forward", "keepalive",
    "statvfs", "fstatvfs", "fsync", "hardlink", "posix-rename",
))


class SSHFieldTests(unittest.TestCase):
    def test_complete_known_names_and_name_lists_are_classified(self):
        for text in (*SSH_NAMES, ",".join(SSH_NAMES), ",".join(reversed(SSH_NAMES))):
            for public in (False, True):
                with self.subTest(length=len(text), public=public):
                    self.assertEqual(cbp.text_kinds(text, (), whole_short=public), set())

    def test_url_and_other_contexts_are_not_protocol_fields(self):
        for name in SSH_NAMES:
            samples = ("mailto:" + name, "https://" + name, "prefix" + name, name + "-suffix.com",
                       " " + name, name + " ", '"' + name + '"', "<string>" + name + "</string>",
                       name + ".cn", name.upper(), name.replace("@", "+account@"))
            for text in samples:
                with self.subTest(name_length=len(name), field_length=len(text)):
                    self.assertEqual(cbp.generic_text(text, frozenset()), text)
                    self.assertIn("email", cbp.text_kinds(text, ()))
        for domain in ("openssh.com", "libssh.org"):
            self.assertIn("email", cbp.text_kinds("person@" + domain, ()))

    def test_partial_and_unknown_name_lists_are_not_classified(self):
        name = SSH_NAMES[0]
        for text in ("," + name, name + ",", name + ",," + name, name + ",unknown",
                     "unknown," + name, name + "," + EMAIL, name + ", " + name,
                     "mailto:" + name + "," + name):
            with self.subTest(field_length=len(text)):
                self.assertEqual(cbp.generic_text(text, frozenset()), text)
                self.assertIn("email", cbp.text_kinds(text, ()))

    def test_registered_values_win_for_names_and_lists(self):
        for name in SSH_NAMES:
            for word in (name, *name.split("@")):
                for text in (name, SSH_NAMES[0] + "," + name):
                    for public in (False, True):
                        with self.subTest(field_length=len(text), word_length=len(word), public=public):
                            self.assertIn(f"private value ({len(word)} chars)",
                                          cbp.text_kinds(text, (word,), whole_short=public))

    def test_unknown_tld_suffix_is_not_removed_by_protocol_classification(self):
        for name in SSH_NAMES:
            text = name + "suffix"
            self.assertEqual(cbp.generic_text(text, frozenset()), text)
            # Preserve the generic detector's existing TLD policy, while registered values still fail.
            self.assertIn(f"private value ({len(name)} chars)", cbp.text_kinds(text, (name,)))


class BinaryNoiseEmailTests(unittest.TestCase):
    """Machine code that reads like person@example.com is not an address (#4497); addresses people write still are."""

    def test_noise_is_not_an_email(self):
        for local, domain in (("B", "9.Sg"), ("xQ", "7.De"), ("a", "12.34.cN")):
            with self.subTest(domain=domain):
                self.assertEqual(cbp.text_kinds(local + "@" + domain, ()), set())

    def test_real_looking_addresses_still_count(self):
        for local, domain in (("person", "company.com"), ("Person", "Company.com"), ("OPS", "COMPANY.COM"),
                              ("me", "team9.io")):
            with self.subTest(domain=domain):
                self.assertIn("email", cbp.text_kinds(local + "@" + domain, ()))


class RustBridgeConstantTests(unittest.TestCase):
    """persona-iphone-bridge's upstream credits are public in their exact context, and only there."""

    def test_aws_lc_credits_are_classified(self):
        for text in ("SHA256 block transform for ARMv8, CRYPTOGAMS by <" + "appro@" + "openssl.org>",
                     "AES GCM module for ARMv8, SPDX BSD-3-Clause by <" + "xiaokang.qian@" + "arm.com>"):
            with self.subTest(text=text):
                self.assertEqual(cbp.text_kinds(text, ()), set())

    def test_the_same_addresses_elsewhere_still_count(self):
        for text in ("mail " + "appro@" + "openssl.org", "<" + "xiaokang.qian@" + "arm.com>",
                     "by <" + "person@" + "openssl.org>", "by <" + "appro@" + "openssl.org.cn>"):
            with self.subTest(text=text):
                self.assertIn("email", cbp.text_kinds(text, ()))


class PublicConstantTests(unittest.TestCase):
    def kinds(self, text, words=(), dependencies=DEPENDENCIES):
        return cbp.text_kinds(text, words, whole_short=True, dependencies=dependencies)

    def test_openssh_request_is_classified(self):
        self.assertEqual(self.kinds("failed to unmarshal " + SSH_REQUEST + " message: %w"), set())
        for text in ("person@" + "openssh.com", "prefix" + SSH_REQUEST, SSH_REQUEST + ".cn"):
            with self.subTest(text=text):
                self.assertIn("email", self.kinds(text))

    def test_ssh_wire_identifiers_in_fields_lists_and_format_strings(self):
        for name in GO_SSH_NAMES:
            for text in (name, '"' + name + '"', "failed to unmarshal " + name + " message: %w",
                         "algorithms=" + name + ",ssh-ed25519", "extension:" + name + ";next"):
                with self.subTest(text=text):
                    self.assertEqual(self.kinds(text, dependencies={"golang.org/x/crypto"}), set())
        self.assertEqual(self.kinds(",".join(GO_SSH_NAMES)), set())

    def test_ssh_classification_requires_crypto_except_existing_swift_fields(self):
        for dependencies in (frozenset(), DEPENDENCIES - {"golang.org/x/crypto"}):
            for name in GO_SSH_NAMES:
                with self.subTest(name=name, dependencies=dependencies):
                    self.assertIn("email", self.kinds("algorithm: " + name, dependencies=dependencies))
                    # Preserve the existing swift-nio-ssh complete-field exception.
                    if name not in SSH_NAMES:
                        self.assertIn("email", self.kinds(name, dependencies=dependencies))

    def test_ssh_domains_and_extended_identifiers_still_fail(self):
        for text in ("person@" + "openssh.com", "other@" + "libssh.org",
                     "aes128-gcm@" + "libssh.org", "curve25519-sha256@" + "openssh.com"):
            with self.subTest(text=text):
                self.assertIn("email", self.kinds(text))
                self.assertIn("email", self.kinds(",".join((*GO_SSH_NAMES, text))))
        for name in GO_SSH_NAMES:
            for boundary in "Az09._%+-":
                for text in (boundary + name, name + boundary):
                    with self.subTest(text=text):
                        self.assertEqual(cbp.generic_text(text, DEPENDENCIES), text)
            for text in ("prefix" + name, name + ".cn", name.replace("@", "+account@"), name.upper()):
                with self.subTest(text=text):
                    self.assertIn("email", self.kinds(text))

    def test_registered_ssh_values_win_over_public_classification(self):
        for name in GO_SSH_NAMES:
            for word in (name, *name.split("@")):
                with self.subTest(name=name, word=word):
                    self.assertIn(f"private value ({len(word)} chars)",
                                  self.kinds("algorithm: " + name, words=(word,)))

    def test_exact_upstream_contact_link_not_the_entire_domain(self):
        self.assertEqual(self.kinds(CONTACT), set())
        for text in ("person@" + "tailscale.com", "support+webclient@" + "tailscale.com",
                     CONTACT.replace("tailscale.com", "tailscale.com.cn"),
                     CONTACT.replace("contact us", "another account")):
            with self.subTest(text=text):
                self.assertIn("email", self.kinds(text))

    def test_adjacent_public_mail_field_is_not_an_email(self):
        field = "title_mail@" + "gmail.com"
        self.assertEqual(self.kinds("constant" + field + "nextConstant"), set())
        self.assertIn("email", self.kinds(field + ".cn"))
        self.assertIn(f"private value ({len(field)} chars)", self.kinds(field, words=(field,)))

    def test_gitlab_ssh_identity_is_not_an_email_or_a_domain_exemption(self):
        identity = "git@" + "gitlab.com"
        self.assertEqual(self.kinds(identity + "/-/issues/not_member"), set())
        self.assertEqual(self.kinds("prefix" + identity + "suffix"), set())
        for text in ("person@" + "gitlab.com", identity + ".cn", "git+owner@" + "gitlab.com",
                     "prefix-" + identity, identity + "-user"):
            with self.subTest(text=text):
                self.assertIn("email", self.kinds(text))
        self.assertIn(f"private value ({len(identity)} chars)", self.kinds(identity, words=(identity,)))

        for network in NETWORKS:
            with self.subTest(network=str(network)):
                self.assertEqual(self.kinds("constant" + str(network) + "nextConstant"), set())
                self.assertIn("private IP", self.kinds(str(network.network_address)))
                self.assertIn("private IP", self.kinds(str(network.network_address) + "/24"))
                self.assertIn("private IP", self.kinds(str(network.network_address) + "/" + str(network.prefixlen) + "0"))
                self.assertIn("private IP", self.kinds(str(network.network_address + 17) + "/24"))

    def test_adjacent_cidrs_in_go_rodata(self):
        link_local = str(ipaddress.ip_network((0xA9FE0000, 16)))
        self.assertEqual(self.kinds(str(NETWORKS[2]) + link_local + "profiles_count"), set())
        self.assertIn("private IP", self.kinds(str(NETWORKS[2]) + "999nextConstant"))

    def test_cloud_metadata_requires_a_known_context(self):
        for text in ("constanthttp://" + METADATA + "/latest/api/token", "http://" + METADATA,
                     METADATA + str(ipaddress.ip_address(int(ipaddress.ip_address(METADATA)) - 1)) + "Metadata-Flavor"):
            with self.subTest(text=text):
                self.assertEqual(self.kinds(text), set())
        for text in (METADATA, "hub=" + METADATA, "https://" + METADATA,
                     "http://" + str(ipaddress.ip_address(int(ipaddress.ip_address(METADATA)) + 1))):
            with self.subTest(text=text):
                self.assertIn("private IP", self.kinds(text))

    def test_classification_requires_the_corresponding_dependency(self):
        samples = [(SSH_REQUEST, "golang.org/x/crypto", "email"),
                   (CONTACT, "github.com/tailscale/web-client-prebuilt", "email"),
                   (str(NETWORKS[0]), "tailscale.com", "private IP"),
                   ("http://" + METADATA, "tailscale.com", "private IP")]
        for text, dependency, kind in samples:
            with self.subTest(dependency=dependency, kind=kind):
                self.assertIn(kind, self.kinds(text, dependencies=()))
                self.assertIn(kind, self.kinds(text, dependencies=DEPENDENCIES - {dependency}))
                self.assertIn(kind, cbp.text_kinds(text, ()))

    def test_registered_values_are_never_removed(self):
        for text, word in ((SSH_REQUEST, SSH_REQUEST),
                           (CONTACT, "support+webclient@" + "tailscale.com"),
                           (str(NETWORKS[0]), str(NETWORKS[0].network_address)),
                           ("http://" + METADATA, METADATA)):
            with self.subTest(text=text):
                self.assertIn(f"private value ({len(word)} chars)", self.kinds(text, words=(word,)))

    def test_unrelated_private_data_next_to_public_constants_still_fails(self):
        address = str(NETWORKS[0].network_address + 17)
        text = f"{SSH_REQUEST} {CONTACT} {NETWORKS[0]} http://{METADATA} {EMAIL} {address} secret-placeholder"
        self.assertEqual(self.kinds(text, words=("secret-placeholder",)),
                         {"email", "private IP", "private value (18 chars)"})

    def test_adjacent_go_constants_are_not_a_banned_name_or_email(self):
        for prefix in ("applink.feishu.cn", "not a typedstream"):
            join = prefix + "/client/chat/" + "open" + "Lark" + " via lark-cli"
            with self.subTest(join=join):
                self.assertEqual(self.kinds("edit_titlerecipe.other_tool" + join + "devices.reconnect"), set())
                # The wrong dependency set, other joins and look-alikes still count, and the kind is named truthfully.
                banned = self.kinds("x" + join + "y", dependencies=())
                self.assertEqual(len(banned), 1)
                self.assertTrue(next(iter(banned)).startswith("banned name"))
                altered = [join.replace(" via lark-cli", ""), "chat/open" + "Lark via other", join + " open" + "Lark"]
                if prefix == "not a typedstream":
                    altered += [join.replace("not a typedstream", "not another parser")]
                else:
                    altered.append(join.replace("feishu.cn", "example.cn"))
                for text in altered:
                    with self.subTest(text=text):
                        self.assertTrue(self.kinds(text))
                self.assertIn("private value (%d chars)" % len(join), self.kinds(join, words=(join,)))
        # Gmail's source-domain constants next to a field name are not addresses; other domains still are.
        gmail = "title_mail@" + "gmail.com" + "extension. updated" + "@googlemail.com" + "no extension"
        self.assertEqual(self.kinds(gmail), set())
        self.assertIn("email", self.kinds("title_mail@" + "company.com"))

    def test_wireguard_identifier_needs_its_dependency_and_exact_text(self):
        identifier = "WireGuard v1 zx2c4 Jason@" + "zx2c4.com"
        text = "byte string" + identifier + "Received message with unknown type"
        for dependency in ("github.com/tailscale/wireguard-go", "golang.zx2c4.com/wireguard"):
            self.assertEqual(self.kinds(text, dependencies={dependency}), set())
        spaced = "byte string " + identifier + " Received"
        self.assertEqual(self.kinds(spaced, dependencies={"golang.zx2c4.com/wireguard"}), set())
        for dependencies in (frozenset(), DEPENDENCIES):
            self.assertIn("email", self.kinds(spaced, dependencies=dependencies))
        wireguard = {"github.com/tailscale/wireguard-go"}
        for other in ("Jason@" + "zx2c4.com", "WireGuard v1 zx2c4 Other@" + "zx2c4.com", identifier + ".cn",
                      "x" + identifier, identifier.replace("zx2c4.com", "zx2c4.io")):
            with self.subTest(text=other):
                self.assertIn("email", self.kinds(other, dependencies=wireguard))
        self.assertIn("private value (%d chars)" % len(identifier),
                      self.kinds(text, words=(identifier,), dependencies=wireguard))

    def test_celgo_macro_example_emails_need_dependency_and_exact_text(self):
        # Split the literals so scripts/privacy_check.py's source scan does not read
        # the upstream tutorial addresses as committed email values.
        examples = ("wiley@acme" + ".co", "aa@milne" + ".co",
                    "tristan@cel" + ".dev", "alice@buf" + ".io")
        celgo = {cbp.CEL_GO_MODULE}
        for address in examples:
            with self.subTest(address=address):
                self.assertEqual(self.kinds("map " + address + " end", dependencies=celgo), set())
                # Without the cel-go dependency the same public constant still counts.
                self.assertIn("email", self.kinds(address, dependencies=frozenset()))
                self.assertIn("email", self.kinds(address, dependencies=DEPENDENCIES))
        # The exact examples embedded in their upstream macro descriptions are classified as a joined blob.
        blob = ("{'wiley@acme" + ".co': 'coyote', 'aa@milne" + ".co': 'bear'}."
                "exists_one(k, k.endsWith('@acme.co')); "
                "['alice@buf" + ".io', 'tristan@cel" + ".dev']."
                "filter(v, v.endsWith('@cel.dev'))")
        self.assertEqual(self.kinds(blob, dependencies=celgo), set())
        # Look-alike addresses, altered domains and a registered private value are never exempted.
        for other in ("wiley@acme" + ".cn", "wiley2@acme" + ".co", "tristan@cel" + ".io",
                      "alice@buf" + ".com", "other@milne" + ".co", "wiley@acme" + ".co.uk"):
            with self.subTest(other=other):
                self.assertIn("email", self.kinds(other, dependencies=celgo))
        self.assertIn("private value (13 chars)",
                      self.kinds("wiley@acme" + ".co",
                                 words=("wiley@acme" + ".co",), dependencies=celgo))

    def test_short_word_matching_remains_unchanged(self):
        self.assertEqual(self.kinds("foobar", words=("foo",)), set())
        self.assertEqual(self.kinds("FOO foo", words=("foo",)), {"private value (3 chars)"})
        self.assertEqual(cbp.text_kinds("foobar", ("foo",)), {"private value (3 chars)"})


class PinnedPublicJSTests(unittest.TestCase):
    filename = "mermaid.min.js"
    fixture = b'const label = "remarkable";\n'

    def scan(self, data, words=("mark",), filename=None, pin=None, extra=None, hermes=None):
        with tempfile.TemporaryDirectory(prefix="bundle-privacy-js-") as directory:
            (Path(directory) / (filename or self.filename)).write_bytes(data)
            if extra is not None:
                (Path(directory) / "private.js").write_bytes(extra)
            if hermes is not None:
                (Path(directory) / "Persona").write_bytes(hermes)
            output = io.StringIO()
            pins = {self.filename: pin or hashlib.sha256(self.fixture).hexdigest()}
            with patch.object(sys, "argv", ["check_bundle_privacy.py", directory]), \
                    patch.object(cbp.pc, "module_paths", return_value=None), \
                    patch.object(cbp.pc, "terms", return_value=(words, set())), \
                    patch.object(cbp.persona_config, "load", return_value={}), \
                    patch.object(cbp, "PUBLIC_JS_SHA256", pins), redirect_stdout(output):
                try:
                    cbp.main()
                except SystemExit as error:
                    return error.code, output.getvalue()
            return 0, output.getvalue()

    def test_only_the_exact_resource_name_and_bytes_are_verified(self):
        resource = Path(cbp.pc.ROOT) / "apple/Persona/Resources/Render" / self.filename
        data = resource.read_bytes()
        self.assertTrue(cbp.verified_public_js(resource, data))
        self.assertFalse(cbp.verified_public_js("another.js", data))
        self.assertFalse(cbp.verified_public_js(resource, data + b" "))
        self.assertFalse(cbp.verified_public_js(resource, b"x" + data[1:]))
        self.assertFalse(cbp.verified_public_js(resource, data[:-1]))
        self.assertFalse(cbp.verified_public_js(resource, b""))

    def test_pinned_short_fragment_is_not_a_complete_private_word(self):
        code, output = self.scan(self.fixture)
        self.assertEqual(code, 0, output)
        code, output = self.scan(self.fixture, pin="0" * 64)
        self.assertNotEqual(code, 0)
        self.assertIn("private value", output)
        self.assertNotIn('"mark"', output)

    def test_changed_appended_and_truncated_resources_fall_back_to_strict_matching(self):
        for data in (self.fixture + b" ", b" " + self.fixture, self.fixture[:-1],
                     self.fixture + b'const account = "mark";'):
            with self.subTest(bytes=len(data)):
                code, output = self.scan(data)
                self.assertNotEqual(code, 0)
                self.assertIn("private value", output)
        code, output = self.scan(self.fixture, filename="another.js")
        self.assertNotEqual(code, 0)
        self.assertIn("private value", output)

    def test_complete_short_words_and_nonletter_values_still_fail(self):
        for text, word in (("'mark'", "mark"), ("'MARK'", "MARK"), ("'mark'", "MARK"),
                           ("remarkable", "remark"),
                           ("prefix1234suffix", "1234"), ("prefixa1b2suffix", "a1b2"),
                           ("prefixab-csuffix", "ab-c")):
            with self.subTest(length=len(word)):
                data = text.encode()
                code, output = self.scan(data, words=(word,), pin=hashlib.sha256(data).hexdigest())
                self.assertNotEqual(code, 0)
                self.assertIn("private value", output)
                self.assertNotIn(text, output)

    def test_generic_emails_and_private_ips_are_not_classified(self):
        address = str(NETWORKS[0].network_address + 17)
        data = (self.fixture.decode() + EMAIL + "\n" + address).encode()
        code, output = self.scan(data, pin=hashlib.sha256(data).hexdigest())
        self.assertNotEqual(code, 0)
        self.assertIn("email", output)
        self.assertIn("private IP", output)
        self.assertNotIn(EMAIL, output)
        self.assertNotIn(address, output)

    def test_hermes_tokens_share_the_pinned_resource_boundary(self):
        # A longer JavaScript token contains the short fragment, but a complete short word still fails.
        code, output = self.scan(self.fixture, hermes=b'["remarkable", (e) => { call(e); }]')
        self.assertEqual(code, 0, output)
        code, output = self.scan(self.fixture, hermes=b'["mark", "remarkable"]')
        self.assertNotEqual(code, 0)
        self.assertIn("Persona: private value (4 chars)", output)

    def test_hermes_boundary_requires_the_unmodified_resource(self):
        for data in (self.fixture + b" ", self.fixture[:-1], b"unrelated"):
            with self.subTest(bytes=len(data)):
                code, output = self.scan(data, hermes=b'["remarkable"]')
                self.assertNotEqual(code, 0)
                self.assertIn("Persona: private value (4 chars)", output)
        code, output = self.scan(self.fixture, pin="0" * 64, hermes=b'["remarkable"]')
        self.assertNotEqual(code, 0)
        self.assertIn("Persona: private value (4 chars)", output)

    def test_other_files_remain_strict_even_next_to_a_pinned_resource(self):
        code, output = self.scan(self.fixture, extra=self.fixture)
        self.assertNotEqual(code, 0)
        self.assertIn("private.js: private value", output)
        self.assertNotIn(self.filename + ": private value", output)

    def test_normalized_fragments_cannot_use_the_public_resource_boundary(self):
        text = "remarkable"
        self.assertEqual(cbp.text_kinds(text, ("mark",), public_js=True, original_text=text), set())
        self.assertIn("private value (4 chars)",
                      cbp.text_kinds(text, ("mark",), public_js=True, original_text="other" + text))
        self.assertIn("private value (4 chars)", cbp.text_kinds(text, ("mark",)))

    def test_provenance_and_scanning_share_the_same_byte_snapshot(self):
        with tempfile.TemporaryDirectory(prefix="bundle-privacy-snapshot-") as directory:
            path = Path(directory) / self.filename
            path.write_bytes(self.fixture)
            snapshot = path.read_bytes()
            path.write_bytes(b"different content")
            fields = list(cbp.texts(str(path), snapshot))
            self.assertEqual(fields, [self.fixture.decode().rstrip("\n")])
            self.assertNotEqual(fields, list(cbp.texts(str(path))))

    def test_actual_mermaid_resource_regression_and_complete_word_detection(self):
        resource = Path(cbp.pc.ROOT) / "apple/Persona/Resources/Render" / self.filename
        data = resource.read_bytes()
        code, output = self.scan(data, words=("ouch",), pin=cbp.PUBLIC_JS_SHA256[self.filename])
        self.assertEqual(code, 0, output)
        code, output = self.scan(data, words=("ouch",), pin="0" * 64)
        self.assertNotEqual(code, 0)
        code, output = self.scan(data, words=("body",), pin=cbp.PUBLIC_JS_SHA256[self.filename])
        self.assertNotEqual(code, 0)
        self.assertIn("private value", output)


class GoDependenciesTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="bundle-privacy-test-")
        self.addCleanup(self.temp.cleanup)
        self.sums = Path(self.temp.name) / "go.sum"
        self.sums.write_text("golang.org/x/crypto v1.0.0 h1:placeholder\n")
        self.tags = Path(self.temp.name) / "build-tags.txt"
        self.tags.write_text("public,ts_omit_aws,ts_omit_ssh\n")
        self.build_info = ("\tdep\tgolang.org/x/crypto\tv1.0.0\th1:placeholder\n"
                           "\tbuild\t-tags=public,ts_omit_aws,ts_omit_ssh\n")

    def dependencies(self, text, returncode=0):
        result = subprocess.CompletedProcess([], returncode, stdout=text)
        with patch.object(cbp.subprocess, "run", return_value=result):
            return cbp.go_dependencies("binary", str(self.sums), str(self.tags))

    def test_checksum_and_public_build_are_required(self):
        self.assertEqual(self.dependencies(self.build_info), {"golang.org/x/crypto"})
        self.assertEqual(self.dependencies(self.build_info.replace("h1:placeholder", "h1:other")), set())
        self.assertEqual(self.dependencies(self.build_info.replace("v1.0.0", "v2.0.0")), set())

    def test_only_the_exact_published_tags_mark_a_public_build(self):
        for tags in ("public", "debug", "public,ts_omit_aws", "public,ts_omit_aws,ts_omit_ssh,debug",
                     "public,ts_omit_aws,ts_omit_ssh,ts_omit_ssh", "ts_omit_aws,ts_omit_ssh"):
            with self.subTest(tags=tags):
                info = self.build_info.replace("-tags=public,ts_omit_aws,ts_omit_ssh", "-tags=" + tags)
                self.assertEqual(self.dependencies(info), set())
        # The file itself may hold only the marker and ts_omit_ feature tags.
        for line in ("public,ts_omit_aws,ts_omit_ssh,debug", "ts_omit_aws,ts_omit_ssh", "public,public"):
            with self.subTest(file=line):
                self.tags.write_text(line + "\n")
                self.assertEqual(self.dependencies(self.build_info.replace(
                    "-tags=public,ts_omit_aws,ts_omit_ssh", "-tags=" + line)), set())
        self.tags.unlink()
        self.assertEqual(self.dependencies(self.build_info), set())

    def test_the_checked_in_tags_file_is_a_public_tag_set(self):
        self.assertIsNotNone(cbp.public_build_tags())

    def test_module_replacements_are_not_trusted(self):
        replaced = self.build_info.replace("\n\tbuild", "\n\t=>\t./local-module\t(devel)\n\tbuild")
        self.assertEqual(self.dependencies(replaced), set())
        no_sum = self.build_info.replace("\th1:placeholder", "")
        self.assertEqual(self.dependencies(no_sum), set())

    def test_unrelated_replacements_do_not_remove_verified_dependencies(self):
        info = self.build_info + "\tdep\tother.module\tv1.0.0\n\t=>\t./local-module\t(devel)\n"
        self.assertEqual(self.dependencies(info), {"golang.org/x/crypto"})

    def test_tool_failures_and_missing_sums_fail_closed(self):
        self.assertEqual(self.dependencies(self.build_info, returncode=1), set())
        for error in (FileNotFoundError(), subprocess.TimeoutExpired("go", 10)):
            with self.subTest(error=type(error).__name__):
                with patch.object(cbp.subprocess, "run", side_effect=error):
                    self.assertEqual(cbp.go_dependencies("binary", str(self.sums), str(self.tags)), set())
        self.sums.unlink()
        self.assertEqual(cbp.go_dependencies("binary", str(self.sums), str(self.tags)), set())


    def test_archive_members_preserve_public_go_context_and_reject_unsafe_paths(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            exe = root / "personad"
            exe.write_bytes(b"public binary")
            with patch.object(cbp, "go_dependencies", return_value={"tailscale.com"}):
                with tarfile.open(root / "release.tar.gz", "w:gz") as archive:
                    archive.add(exe, arcname="Persona-0.6.0-linux-amd64/personad")
                members = list(cbp.archive_members(str(root / "release.tar.gz")))
                self.assertEqual(members, [("Persona-0.6.0-linux-amd64/personad", b"public binary")])
                with zipfile.ZipFile(root / "release.zip", "w") as archive:
                    archive.write(exe, "Persona-0.6.0-windows-amd64/personad.exe")
                    archive.writestr("Persona-0.6.0-windows-amd64/persona-link-windows-amd64.exe", b"link")
                self.assertEqual(len(list(cbp.archive_members(str(root / "release.zip")))), 2)
                with tarfile.open(root / "unsafe.tar.gz", "w:gz") as archive:
                    archive.add(exe, arcname="../outside")
                with self.assertRaisesRegex(ValueError, "unsafe path"):
                    list(cbp.archive_members(str(root / "unsafe.tar.gz")))
                self.assertEqual(cbp.public_archive_dependencies("personad", True), {"tailscale.com"})
                self.assertEqual(cbp.public_archive_dependencies("other.exe", True), set())
                self.assertEqual(cbp.public_archive_dependencies("other", True), set())

    def test_the_windows_screen_helper_is_a_recognized_release_member(self):
        """native/persona-screen: the Windows-only helper published beside the node builds is scanned like them."""
        self.assertTrue(cbp.is_public_go_archive_member("persona-screen-windows-amd64.exe"))
        self.assertTrue(cbp.is_public_go_archive_member("persona-screen-windows-arm64.exe"))

    def scan_dir(self, directory, words=(), public=True, config=None, dependencies=DEPENDENCIES):
        output = io.StringIO()
        args = ["check_bundle_privacy.py"] + (["--whole-short"] if public else []) + [str(directory)]
        with patch.object(sys, "argv", args), patch.object(cbp.pc, "module_paths", return_value=None), \
                patch.object(cbp.pc, "terms", return_value=(words, set())), \
                patch.object(cbp.persona_config, "load", return_value=config or {}), \
                patch.object(cbp, "go_dependencies", return_value=dependencies), redirect_stdout(output):
            try:
                cbp.main()
            except SystemExit as error:
                return error.code, output.getvalue()
        return 0, output.getvalue()

    def test_release_archives_scan_non_executable_files_without_go_dependency_exemptions(self):
        with tempfile.TemporaryDirectory(prefix="bundle-privacy-archive-") as directory:
            root = Path(directory)
            tar_dir = root / "tar"
            tar_dir.mkdir()
            with tarfile.open(tar_dir / "release.tar.gz", "w:gz") as archive:
                payload = ("contact " + EMAIL + "\n").encode()
                info = tarfile.TarInfo("Persona-0.6.0-linux-amd64/README.md")
                info.size = len(payload)
                archive.addfile(info, io.BytesIO(payload))
            code, output = self.scan_dir(tar_dir)
            self.assertNotEqual(code, 0, output)
            self.assertIn("email", output)

            zip_dir = root / "zip"
            zip_dir.mkdir()
            with zipfile.ZipFile(zip_dir / "release.zip", "w") as archive:
                archive.writestr("Persona-0.6.0-windows-amd64/config.json", '{"host":"privatehost"}')
            code, output = self.scan_dir(zip_dir, words=("privatehost",))
            self.assertNotEqual(code, 0, output)
            self.assertIn("private value", output)

            dep_dir = root / "dep"
            dep_dir.mkdir()
            with tarfile.open(dep_dir / "release.tar.gz", "w:gz") as archive:
                payload = CONTACT.encode()
                info = tarfile.TarInfo("Persona-0.6.0-linux-amd64/notes.txt")
                info.size = len(payload)
                archive.addfile(info, io.BytesIO(payload))
            code, output = self.scan_dir(dep_dir, dependencies=DEPENDENCIES)
            self.assertNotEqual(code, 0, output)
            self.assertIn("email", output)

            cli_dir = root / "cli"
            cli_dir.mkdir()
            with tarfile.open(cli_dir / "release.tar.gz", "w:gz") as archive:
                payload = CONTACT.encode()
                info = tarfile.TarInfo("Persona-0.6.0-linux-amd64/personad")
                info.size = len(payload)
                archive.addfile(info, io.BytesIO(payload))
            code, output = self.scan_dir(cli_dir, dependencies=DEPENDENCIES)
            self.assertEqual(code, 0, output)

    def test_release_archives_fail_closed_on_symlinks_and_oversized_members(self):
        with tempfile.TemporaryDirectory(prefix="bundle-privacy-unsafe-archive-") as directory:
            root = Path(directory)

            tar_sym_dir = root / "tar-sym"
            tar_sym_dir.mkdir()
            with tarfile.open(tar_sym_dir / "release.tar.gz", "w:gz") as archive:
                info = tarfile.TarInfo("Persona-0.6.0-linux-amd64/link")
                info.type = tarfile.SYMTYPE
                info.linkname = "/etc/passwd"
                archive.addfile(info)
            with self.assertRaises(ValueError):
                list(cbp.archive_members(str(tar_sym_dir / "release.tar.gz")))
            code, output = self.scan_dir(tar_sym_dir)
            self.assertNotEqual(code, 0, output)
            self.assertIn("invalid release archive", output)

            zip_sym_dir = root / "zip-sym"
            zip_sym_dir.mkdir()
            with zipfile.ZipFile(zip_sym_dir / "release.zip", "w") as archive:
                zinfo = zipfile.ZipInfo("Persona-0.6.0-windows-amd64/link")
                zinfo.external_attr = (stat.S_IFLNK | 0o777) << 16
                archive.writestr(zinfo, "/etc/passwd")
            with self.assertRaises(ValueError):
                list(cbp.archive_members(str(zip_sym_dir / "release.zip")))
            code, output = self.scan_dir(zip_sym_dir)
            self.assertNotEqual(code, 0, output)
            self.assertIn("invalid release archive", output)

            oversized_zip = root / "oversized.zip"
            with zipfile.ZipFile(oversized_zip, "w") as archive:
                archive.writestr("Persona-0.6.0-windows-amd64/personad.exe", b"x")
            real_infolist = zipfile.ZipFile.infolist

            def fake_infolist(archive_self):
                entries = real_infolist(archive_self)
                for entry in entries:
                    entry.file_size = 512 * 1024 * 1024 + 1
                return entries

            with patch.object(zipfile.ZipFile, "infolist", fake_infolist):
                with self.assertRaises(ValueError):
                    list(cbp.archive_members(str(oversized_zip)))

            oversized_tar = root / "oversized.tar.gz"
            with tarfile.open(oversized_tar, "w:gz") as archive:
                info = tarfile.TarInfo("Persona-0.6.0-linux-amd64/personad")
                info.size = 1
                archive.addfile(info, io.BytesIO(b"x"))
            real_iter = tarfile.TarFile.__iter__

            def fake_iter(archive_self):
                for entry in real_iter(archive_self):
                    entry.size = 512 * 1024 * 1024 + 1
                    yield entry

            with patch.object(tarfile.TarFile, "__iter__", fake_iter):
                with self.assertRaises(ValueError):
                    list(cbp.archive_members(str(oversized_tar)))

    def scan(self, text, words=(), public=True, config=None, dependencies=DEPENDENCIES):
        with tempfile.TemporaryDirectory(prefix="bundle-privacy-test-") as directory:
            (Path(directory) / "binary").write_bytes(text if isinstance(text, bytes) else text.encode())
            output = io.StringIO()
            args = ["check_bundle_privacy.py"] + (["--whole-short"] if public else []) + [directory]
            with patch.object(sys, "argv", args), patch.object(cbp.pc, "module_paths", return_value=None), \
                    patch.object(cbp.pc, "terms", return_value=(words, set())), \
                    patch.object(cbp.persona_config, "load", return_value=config or {}), \
                    patch.object(cbp, "go_dependencies", return_value=dependencies), redirect_stdout(output):
                try:
                    cbp.main()
                except SystemExit as error:
                    return error.code, output.getvalue()
            return 0, output.getvalue()

    def test_public_binary_scan_classifies_verified_constants(self):
        text = f"{SSH_REQUEST}\n{CONTACT}\n{NETWORKS[0]}\nhttp://{METADATA}"
        code, output = self.scan(text)
        self.assertEqual(code, 0, output)
        self.assertIn("check_bundle_privacy: clean", output)

    def test_public_binary_ssh_rodata_regression(self):
        text = "\0".join((",".join(GO_SSH_NAMES), *("ssh: %s [" + name + "]" for name in GO_SSH_NAMES)))
        code, output = self.scan(text)
        self.assertEqual(code, 0, output)
        self.assertIn("check_bundle_privacy: clean", output)
        for dependencies in (frozenset(), DEPENDENCIES - {"golang.org/x/crypto"}):
            code, output = self.scan(text, dependencies=dependencies)
            self.assertNotEqual(code, 0)
            self.assertIn("email", output)
        for address in ("person@" + "openssh.com", "other@" + "libssh.org"):
            code, output = self.scan(text + "," + address)
            self.assertNotEqual(code, 0)
            self.assertIn("email", output)
            self.assertNotIn(address, output)
        for name in GO_SSH_NAMES:
            code, output = self.scan(text, words=(name,))
            self.assertNotEqual(code, 0)
            self.assertIn("private value", output)
            self.assertNotIn(name, output)

    def test_registered_values_still_fail_and_are_not_logged(self):
        for text, value in ((CONTACT, "support+webclient@" + "tailscale.com"),
                            ("http://" + METADATA, METADATA)):
            with self.subTest(value=value):
                code, output = self.scan(text, words=(value,))
                self.assertNotEqual(code, 0)
                self.assertIn("private value", output)
                self.assertNotIn(value, output)

    def test_unknown_private_data_still_fails_and_is_not_logged(self):
        address = str(NETWORKS[1].network_address + 17)
        code, output = self.scan(CONTACT + "\n" + EMAIL + "\n" + address)
        self.assertNotEqual(code, 0)
        self.assertIn("email", output)
        self.assertIn("private IP", output)
        self.assertNotIn(EMAIL, output)
        self.assertNotIn(address, output)

    def test_gzip_members_in_a_binary_are_scanned_inflated(self):
        # A Go build embeds the runtime packages as gzipped tars (server/internal/runtimepkg): their text must count.
        def member(text):
            archive = io.BytesIO()
            with tarfile.open(fileobj=archive, mode="w") as tar:
                data = text.encode()
                info = tarfile.TarInfo("runtime-sdk/lib/runtime.js")
                info.size = len(data)
                tar.addfile(info, io.BytesIO(data))
            return gzip.compress(archive.getvalue(), compresslevel=9, mtime=0)

        word = "privatehost"
        plain = member("const a = 1;\n" * 50)
        # Filler that does not compress to nothing, so half the member still holds the start of the file.
        long = member("// " + word + " " + "".join("%x" % i for i in range(3000)))
        for name, data in (
                ("alone", member("export const host = '" + word + "'")),
                ("inside a binary", b"\x7fELF\x00" * 64 + member("// " + word) + b"\x00\x1f\x8b\x08junk" * 8),
                ("after another member", plain + member("// " + word)),
                ("cut short", long[:len(long) // 2])):
            with self.subTest(name):
                self.assertNotIn(word.encode(), data)
                code, output = self.scan(data, words=(word,))
                self.assertNotEqual(code, 0)
                self.assertIn("private value", output)
                self.assertNotIn(word, output)
        code, output = self.scan(member("mail " + EMAIL))
        self.assertNotEqual(code, 0)
        self.assertIn("email", output)
        code, output = self.scan(plain + b"\x1f\x8b\x08\x00" * 4, words=(word,))
        self.assertEqual(code, 0, output)

    def test_app_accepts_only_the_exact_configured_public_relay_url(self):
        relay = "https://relay.example.test/relay"
        config = {"app": {"push_relay": relay}}
        words = ("relay.example.test", relay)
        for text in (relay, '<string>' + relay + '</string>'):
            with self.subTest(text=text):
                code, output = self.scan(text, words=words, public=False, config=config)
                self.assertEqual(code, 0, output)
        for text in (relay + "/private", relay + "?token=placeholder", relay + "#context",
                     relay + ".other", "relay.example.test", "person@relay.example.test",
                     "https://user@relay.example.test/relay", relay + "\nrelay.example.test"):
            with self.subTest(text=text):
                code, output = self.scan(text, words=words, public=False, config=config)
                self.assertNotEqual(code, 0)
                self.assertIn("private value", output)
        code, _ = self.scan(relay, words=words, public=True, config=config)
        self.assertNotEqual(code, 0)

    def test_non_public_or_invalid_relay_urls_remain_private(self):
        for relay in ("http://relay.example.test/relay", "https://user:password@relay.example.test/relay",
                      "https://relay.example.test/relay?token=placeholder", "https://relay.example.test/other",
                      "https://localhost/relay", "https://203.0.113.17/relay", "https://[invalid/relay",
                      "https://relay.example.test:8443/relay"):
            with self.subTest(relay=relay):
                code, output = self.scan(relay, words=(relay,), public=False, config={"app": {"push_relay": relay}})
                self.assertNotEqual(code, 0)
                self.assertIn("private value", output)
        for relay in (None, [], {}):
            self.assertEqual(cbp.remove_public_relay_url("private-placeholder", relay), "private-placeholder")

    def test_published_binary_accepts_only_the_exact_public_download_url(self):
        site = "https://site.example.test"
        url = site + "/dl"
        words = ("site.example.test", site)
        for config in ({"publish": {"site_url": site}}, {"publish": {"site_url": site + "/"}}):
            code, output = self.scan(url, words=words, config=config)
            self.assertEqual(code, 0, output)
        config = {"publish": {"site_url": site}}
        for text in (site, url + "/private", url + "?token=placeholder", url + ".other", "site.example.test",
                     "person@site.example.test", "https://user@site.example.test/dl", url + "\nsite.example.test"):
            with self.subTest(text=text):
                code, output = self.scan(text, words=words, config=config)
                self.assertNotEqual(code, 0)
                self.assertIn("private value", output)
                self.assertNotIn("site.example.test", output)
        code, _ = self.scan(url, words=words, public=False, config=config)  # app bundles do not carry it
        self.assertNotEqual(code, 0)
        for bad in ("http://site.example.test", "https://203.0.113.17", "https://site.example.test:8443"):
            with self.subTest(site=bad):
                code, _ = self.scan(bad + "/dl", words=(bad + "/dl",), config={"publish": {"site_url": bad}})
                self.assertNotEqual(code, 0)

    def test_published_binary_accepts_the_configured_update_url_and_site_feed(self):
        # publish.update_url (#4522): the binaries carry it, while the site itself still legitimately serves /dl.
        url = "https://releases.example.test/owner/repo/releases/latest/download"
        words = ("releases.example.test", "site.example.test")
        config = {"publish": {"site_url": "https://site.example.test", "update_url": url + "/"}}
        code, output = self.scan(url + "\nhttps://site.example.test/dl", words=words, config=config)
        self.assertEqual(code, 0, output)
        for text in (url + "/private", url + "?token=placeholder", "https://releases.example.test/owner",
                     "person@releases.example.test"):
            with self.subTest(text=text):
                code, output = self.scan(text, words=words + ("site.example.test",), config=config)
                self.assertNotEqual(code, 0)
                self.assertIn("private value", output)

    def test_published_binary_scan_uses_the_inherited_update_url_override(self):
        configured = "https://configured.example.test/releases/latest/download"
        override = "https://override.example.test/releases/latest/download"
        config = {"publish": {"update_url": configured}}
        with patch.dict(os.environ, {"PERSONA_UPDATE_URL": override}):
            code, output = self.scan(override, words=("override.example.test",), config=config)
            self.assertEqual(code, 0, output)
            self.assertEqual(cbp.public_download_url(config), (override, "/releases/latest/download"))

    def test_published_binary_scan_allows_override_and_site_dl_feeds(self):
        configured = "https://configured.example.test/releases/latest/download"
        override = "https://override.example.test/releases/latest/download"
        site = "https://site.example.test"
        config = {"publish": {"site_url": site, "update_url": configured}}
        with patch.dict(os.environ, {"PERSONA_UPDATE_URL": override}):
            code, output = self.scan(override + "\n" + site + "/dl", words=("override.example.test", "site.example.test"), config=config)
            self.assertEqual(code, 0, output)
            self.assertEqual(cbp.public_download_urls(config), [(override, "/releases/latest/download"), (site + "/dl", "/dl")])

    def test_the_app_ssh_algorithm_names_are_not_emails(self):
        names = "\n".join(a + "@" + d for a, d in (("aes256-gcm", "openssh.com"), ("curve25519-sha256", "libssh.org"),
                                                    ("ssh-ed25519-cert-v01", "openssh.com")))
        code, output = self.scan(names, public=False)
        self.assertEqual(code, 0, output)
        comma_names = ",".join(a + "@" + d for a, d in (("aes256-gcm", "openssh.com"), ("curve25519-sha256", "libssh.org"),
                                                         ("ssh-ed25519-cert-v01", "openssh.com")))
        code, output = self.scan(comma_names, public=False)
        self.assertEqual(code, 0, output)
        for other in ("person@" + "openssh.com", "xaes256-gcm@" + "openssh.com", "aes256-gcm@" + "openssh.com.cn"):
            with self.subTest(other=other):
                code, output = self.scan(other, public=False)
                self.assertNotEqual(code, 0)
                self.assertIn("email", output)

    def test_original_field_boundaries_survive_inherent_id_normalization(self):
        config = {"app": {"bundle_id": "public.bundle", "team_id": "PUBLIC_TEAM"}}
        for name in (*SSH_NAMES, ",".join(SSH_NAMES)):
            for value in ("public.bundle", "PUBLIC_TEAM"):
                for text in (value + name, name + value):
                    code, output = self.scan(text, public=False, config=config)
                    self.assertNotEqual(code, 0)
                    self.assertIn("email", output)

    def test_protocol_fields_do_not_hide_unrelated_data_or_registered_values(self):
        for public in (False, True):
            code, output = self.scan("\0".join(SSH_NAMES), public=public)
            self.assertEqual(code, 0, output)
            code, output = self.scan("\0".join((*SSH_NAMES, EMAIL)), public=public)
            self.assertNotEqual(code, 0)
            self.assertIn("email", output)
            self.assertNotIn(EMAIL, output)
            for name in SSH_NAMES:
                code, output = self.scan(name, words=(name,), public=public)
                self.assertNotEqual(code, 0)
                self.assertIn("private value", output)
                self.assertNotIn(name, output)
                if not public:  # Only verified Go dependencies allow names inside surrounding context.
                    code, output = self.scan("mailto:" + name, public=public)
                    self.assertNotEqual(code, 0)
                    self.assertIn("email", output)

    def test_app_mode_stays_strict(self):
        code, output = self.scan(CONTACT + "\n" + str(NETWORKS[0]), public=False)
        self.assertNotEqual(code, 0)
        self.assertIn("email", output)
        self.assertIn("private IP", output)


class MacBundleTests(unittest.TestCase):
    """The Mac app's layout: Contents/MacOS/<binary>, Contents/embedded.provisionprofile, universal binaries."""

    def scan(self, files, words):
        with tempfile.TemporaryDirectory(prefix="bundle-privacy-mac-") as directory:
            for name, data in files.items():
                path = Path(directory) / "Persona.app" / "Contents" / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(data)
            output = io.StringIO()
            with patch.object(sys, "argv", ["check_bundle_privacy.py", str(Path(directory) / "Persona.app")]), \
                    patch.object(cbp.pc, "module_paths", return_value=None), \
                    patch.object(cbp.pc, "terms", return_value=(words, set())), \
                    patch.object(cbp.persona_config, "load", return_value={}), redirect_stdout(output):
                try:
                    cbp.main()
                except SystemExit as error:
                    return error.code, output.getvalue()
            return 0, output.getvalue()

    def test_values_in_the_mac_binary_fail_and_the_profile_is_skipped(self):
        value = "private-host-name"
        code, output = self.scan({"MacOS/Persona": b"..." + value.encode(), "embedded.provisionprofile": value.encode()},
                                 (value,))
        self.assertNotEqual(code, 0)
        self.assertIn("Contents/MacOS/Persona", output)
        self.assertNotIn("provisionprofile", output)
        self.assertNotIn(value, output)

    def test_a_universal_binary_is_scanned_past_its_first_slice(self):
        value = "private-host-name"
        fat = b"\xca\xfe\xba\xbe" + b"\0" * 60 + b"second slice " + value.encode()
        code, output = self.scan({"MacOS/Persona": fat}, (value,))
        self.assertNotEqual(code, 0, output)


# Every kind of value `plutil -convert xml1` prints, and the text it prints for them (macOS 27.2), read as text like the
# scan used to: key order by UTF-16 code unit, reals as %.17g, a UID as CF$UID, data lines of 68 columns at one tab and
# 12 columns at the 8-tab cap, CR LF read as LF.
EVERY_VALUE = {
    "text": "a & b < c > d\r\ne",
    "\U0001f600": True,
    "\uffef": False,
    "numbers": [-1, 2 ** 64 - 1, 0.1, -0.0, float("inf"), 1e300],
    "date": datetime.datetime(2026, 11, 14, 10, 19, 52, 500000),
    "data": bytes(range(52)),
    "deep": [[[[[[[[bytes(range(12))]]]]]]]],
    "archive": plistlib.UID(7),
    "empty": [[], {}],
}
EVERY_VALUE_XML = (
    '<?xml version="1.0" encoding="UTF-8"?>\n'
    '<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">\n'
    '<plist version="1.0">\n'
    "<dict>\n"
    "\t<key>archive</key>\n"
    "\t<dict>\n"
    "\t\t<key>CF$UID</key>\n"
    "\t\t<integer>7</integer>\n"
    "\t</dict>\n"
    "\t<key>data</key>\n"
    "\t<data>\n"
    "\tAAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8gISIjJCUmJygpKissLS4vMDEy\n"
    "\tMw==\n"
    "\t</data>\n"
    "\t<key>date</key>\n"
    "\t<date>2026-11-14T10:19:52Z</date>\n"
    "\t<key>deep</key>\n"
    "\t<array>\n"
    "\t\t<array>\n"
    "\t\t\t<array>\n"
    "\t\t\t\t<array>\n"
    "\t\t\t\t\t<array>\n"
    "\t\t\t\t\t\t<array>\n"
    "\t\t\t\t\t\t\t<array>\n"
    "\t\t\t\t\t\t\t\t<array>\n"
    "\t\t\t\t\t\t\t\t\t<data>\n"
    "\t\t\t\t\t\t\t\tAAECAwQFBgcI\n"
    "\t\t\t\t\t\t\t\tCQoL\n"
    "\t\t\t\t\t\t\t\t\t</data>\n"
    "\t\t\t\t\t\t\t\t</array>\n"
    "\t\t\t\t\t\t\t</array>\n"
    "\t\t\t\t\t\t</array>\n"
    "\t\t\t\t\t</array>\n"
    "\t\t\t\t</array>\n"
    "\t\t\t</array>\n"
    "\t\t</array>\n"
    "\t</array>\n"
    "\t<key>empty</key>\n"
    "\t<array>\n"
    "\t\t<array/>\n"
    "\t\t<dict/>\n"
    "\t</array>\n"
    "\t<key>numbers</key>\n"
    "\t<array>\n"
    "\t\t<integer>-1</integer>\n"
    "\t\t<integer>18446744073709551615</integer>\n"
    "\t\t<real>0.10000000000000001</real>\n"
    "\t\t<real>0.0</real>\n"
    "\t\t<real>+infinity</real>\n"
    "\t\t<real>1.0000000000000001e+300</real>\n"
    "\t</array>\n"
    "\t<key>text</key>\n"
    "\t<string>a &amp; b &lt; c &gt; d\n"
    "e</string>\n"
    "\t<key>\U0001f600</key>\n"
    "\t<true/>\n"
    "\t<key>\uffef</key>\n"
    "\t<false/>\n"
    "</dict>\n"
    "</plist>\n"
)


class BinaryPlistTests(unittest.TestCase):
    address = str(ipaddress.ip_address(0x0A01010B))

    @staticmethod
    def marker(kind, length):
        return bytes([kind << 4 | length]) if length < 15 else bytes([kind << 4 | 15, 0x12]) + struct.pack(">I", length)

    @classmethod
    def string(cls, text, utf16=False):
        data = text.encode("utf-16be" if utf16 else "ascii")
        return cls.marker(6 if utf16 else 5, len(data) // (2 if utf16 else 1)) + data

    @staticmethod
    def plist(objects, width=2, *, before=b"", padding=b"", offset_padding=b"", tail=b""):
        data = bytearray(b"bplist00" + before)
        offsets = []
        for obj in objects:
            offsets.append(len(data))
            data.extend(obj + b"\0")  # Separate object text, rather than creating one enormous printable field.
        data.extend(padding)
        table = len(data)
        data.extend(b"".join(struct.pack(">I", offset) for offset in offsets) + offset_padding)
        return bytes(data) + struct.pack(">6xBBQQQ", 4, width, len(objects), 0, table) + tail

    @classmethod
    def reference_objects(cls, text, kind=10, width=2):
        raw = text.encode()
        raw += b"\0" * (-len(raw) % width)
        refs = [int.from_bytes(raw[i:i + width], "big") for i in range(0, len(raw), width)]
        keys = b"".join(i.to_bytes(width, "big") for i in range(1, len(refs) + 1)) if kind == 13 else b""
        root = cls.marker(kind, len(refs)) + keys + raw
        # Unique string objects make dictionary keys valid too; the large indexes are deliberate, not text values.
        return [root] + [cls.string("item%d" % i) for i in range(1, max(refs) + 1)]

    def scan(self, data, words=()):
        with tempfile.TemporaryDirectory(prefix="bundle-privacy-plist-") as directory:
            path = Path(directory) / "Localizable.strings"
            path.write_bytes(data)
            output = io.StringIO()
            with patch.object(sys, "argv", ["check_bundle_privacy.py", directory]), \
                    patch.object(cbp.pc, "module_paths", return_value=None), \
                    patch.object(cbp.pc, "terms", return_value=(words, set())), \
                    patch.object(cbp.persona_config, "load", return_value={}), redirect_stdout(output):
                try:
                    cbp.main()
                except SystemExit as error:
                    return error.code, output.getvalue()
            return 0, output.getvalue()

    def test_valid_reference_bytes_are_not_generic_addresses(self):
        for kind in (10, 13):
            for width in (1, 2):
                for text in (self.address, EMAIL) if width == 1 else (self.address,):
                    with self.subTest(kind=kind, width=width, length=len(text)):
                        data = self.plist(self.reference_objects(text, kind, width), width)
                        self.assertIsInstance(plistlib.loads(data), list if kind == 10 else dict)
                        ranges, strings = cbp.plist_references(data)
                        self.assertTrue(ranges)
                        self.assertFalse(any(cbp.pc.problems(value, []) for value in strings))
                        self.assertTrue(any(text.encode() in match.group() for match in cbp.PRINTABLE.finditer(data)))
                        code, output = self.scan(data)
                        self.assertEqual(code, 0, output)

    def test_real_ascii_and_utf16_keys_and_values_still_fail(self):
        for utf16 in (False, True):
            for text, kind in ((self.address, "private IP"), (EMAIL, "email")):
                for as_key in (False, True):
                    with self.subTest(utf16=utf16, kind=kind, as_key=as_key):
                        values = (text, "safe") if as_key else ("safe", text)
                        data = self.plist([b"\xd1\x00\x01\x00\x02", *(self.string(v, utf16) for v in values)])
                        self.assertTrue(cbp.plist_references(data)[0])
                        code, output = self.scan(data)
                        self.assertNotEqual(code, 0)
                        self.assertIn(kind, output)
                        self.assertNotIn(text, output)

    def test_unreferenced_strings_and_data_are_not_hidden(self):
        for text, kind in ((self.address, "private IP"), (EMAIL, "email")):
            for obj in (self.string(text), self.string(text, True), self.marker(4, len(text)) + text.encode()):
                with self.subTest(kind=kind, marker=obj[0]):
                    objects = self.reference_objects(self.address) + [obj]
                    data = self.plist(objects)
                    self.assertTrue(cbp.plist_references(data)[0])
                    code, output = self.scan(data)
                    self.assertNotEqual(code, 0)
                    self.assertIn(kind, output)
                    self.assertNotIn(text, output)

    def test_referenced_data_and_padding_and_trailing_bytes_still_fail(self):
        for text, kind in ((self.address, "private IP"), (EMAIL, "email")):
            raw = b"\0" + text.encode() + b"\0"
            objects = self.reference_objects(self.address)
            samples = [self.plist(objects, **{location: raw}) for location in
                       ("before", "padding", "offset_padding", "tail")]
            samples.append(self.plist([b"\xa1\x00\x01", self.marker(4, len(raw)) + raw]))
            for index, data in enumerate(samples):
                with self.subTest(kind=kind, location=index):
                    code, output = self.scan(data)
                    self.assertNotEqual(code, 0)
                    self.assertIn(kind, output)
                    self.assertNotIn(text, output)

    def test_configured_values_still_match_reference_bytes_and_strings(self):
        for text in (self.address, EMAIL, "private-placeholder"):
            reference_data = tuple(self.plist(self.reference_objects(text, width=width), width=width)
                                   for width in ((1, 2) if text == self.address else (1,)))
            for data in (*reference_data, self.plist([self.string(text)]), self.plist([self.string(text, True)])):
                with self.subTest(length=len(text), bytes=len(data)):
                    code, output = self.scan(data, (text,))
                    self.assertNotEqual(code, 0)
                    self.assertIn("private value (%d chars)" % len(text), output)
                    self.assertNotIn(text, output)

    def test_malformed_references_and_objects_do_not_exclude_any_bytes(self):
        objects = self.reference_objects(self.address)
        # Keep the pseudo-address in valid-looking references while invalidating other parts of the structure.
        samples = [self.plist(objects + [b"\xa1\xff\xff"]),  # out-of-range unreachable reference
                   self.plist(objects + [b"\xa1" + len(objects).to_bytes(2, "big")]),  # unreachable self-cycle
                   self.plist(objects + [b"\x7f"]),  # unsupported object
                   self.plist(objects + [b"\x5f\x14"]),  # invalid extended length
                   self.plist(objects + [b"\x5e"]),  # truncated object
                   self.plist(objects + [b"\xd1\x00\x00\x00\x01"])]  # non-string dictionary key
        original = self.plist(objects)
        table = struct.unpack_from(">Q", original, len(original) - 8)[0]
        for offset, replacement in ((len(original) - 26, b"\0"),  # bad offset width
                                    (len(original) - 25, b"\0"),  # bad reference width
                                    (len(original) - 16, struct.pack(">Q", len(objects))),  # bad root
                                    (table + 4, struct.pack(">I", 8)),  # duplicate offsets
                                    (table + 4, struct.pack(">I", 9)),  # overlapping objects
                                    (table + 4, struct.pack(">I", table))):  # out-of-bounds offset
            samples.append(original[:offset] + replacement + original[offset + len(replacement):])
        samples.extend((original[:-1], original + b"trailing"))
        for index, data in enumerate(samples):
            with self.subTest(mutation=index):
                self.assertEqual(cbp.plist_references(data)[0], [])
                code, output = self.scan(data)
                self.assertNotEqual(code, 0)
                self.assertIn("private IP", output)
                self.assertNotIn(self.address, output)

    def test_malformed_plists_and_raw_data_do_not_hide_utf16_addresses(self):
        for text, kind in ((self.address, "private IP"), (EMAIL, "email")):
            raw = text.encode("utf-16be")
            samples = (self.plist([b"\xa1\xff\xff", self.string(text, True)]),
                       b"bplist00" + self.string(text, True),
                       self.plist([b"\xa1\x00\x01", self.marker(4, len(raw)) + raw]),
                       self.plist(self.reference_objects(self.address), padding=raw))
            for index, data in enumerate(samples):
                with self.subTest(kind=kind, location=index):
                    code, output = self.scan(data)
                    self.assertNotEqual(code, 0)
                    self.assertIn(kind, output)
                    self.assertNotIn(text, output)

    def test_binary_plist_scanning_uses_the_supplied_snapshot(self):
        with tempfile.TemporaryDirectory(prefix="bundle-privacy-plist-snapshot-") as directory:
            path = Path(directory) / "Localizable.strings"
            path.write_bytes(self.plist([self.string("safe")]))
            snapshot = self.plist([self.string(self.address, True)])
            self.assertTrue(any("private IP" in cbp.text_kinds(text, ()) for text in cbp.texts(str(path), snapshot)))

    def odd_plists(self):
        """Plists the scan reads differently: unvalidated object tables, values without printable bytes, empty XML."""
        unreachable = b"\x7f"  # an unsupported object no reference reaches: the object table doesn't validate
        return {
            "integer": self.plist([b"\xd1\x00\x01\x00\x02", self.string("port"), b"\x11\x20\xfb", unreachable]),
            "UTF-16": self.plist([b"\xd1\x00\x01\x00\x02", self.string("name"), self.string("\u5f20\u4e09", True),
                                  unreachable]),
            "float32": self.plist([b"\xa1\x00\x01", b"\x22" + struct.pack(">f", 0.1)]),
            "16-byte integer": self.plist([b"\xa1\x00\x01", b"\x14" + bytes(15) + b"\x05"]),
            "shared object": self.plist([b"\xa2\x00\x01\x00\x01", self.string("twice")]),
            "cycle": self.plist([b"\xa1\x00\x01", b"\xa1\x00\x00"]),
            "integer key": self.plist([b"\xd1\x00\x01\x00\x02", b"\x10\x05", self.string("value")]),
            "NUL": self.plist([self.string("a\0b")]),
            "set": self.plist([b"\xc1\x00\x01", self.string("member")]),
            "not a plist": b"bplist00" + bytes(40),
        }

    def test_the_xml_view_is_plutils_text_without_plutil(self):
        """#7571: plutil is macOS only; the XML view is the text the scan read from `plutil -convert xml1` before."""
        for sort_keys in (True, False):
            with self.subTest(sort_keys=sort_keys):
                data = plistlib.dumps(EVERY_VALUE, fmt=plistlib.FMT_BINARY, sort_keys=sort_keys)
                self.assertEqual(cbp.plist_xml(data), EVERY_VALUE_XML)
        plists = self.odd_plists()
        self.assertEqual(cbp.plist_xml(plists["integer"]).count("<integer>8443</integer>"), 1)
        self.assertEqual(cbp.plist_xml(plists["float32"]).count("<real>0.10000000149011612</real>"), 1)
        self.assertEqual(cbp.plist_xml(plists["shared object"]).count("<string>twice</string>"), 2)
        # macOS 26's plutil prints a string with NUL as it is (older ones printed nothing).
        self.assertEqual(cbp.plist_xml(plists["NUL"]), cbp.PLIST_XML_HEAD + "<string>a\0b</string>\n</plist>\n")
        for name in ("cycle", "integer key", "set", "not a plist"):
            with self.subTest(name=name):
                self.assertEqual(cbp.plist_xml(plists[name]), "")

    # The reference is macOS's plutil: swift-corelibs-foundation's Linux plutil reads a string with NUL and refuses
    # some values macOS prints.
    @unittest.skipUnless(sys.platform == "darwin" and shutil.which("plutil"), "plutil is macOS only")
    def test_the_xml_view_matches_plutil(self):
        samples = dict(self.odd_plists(), every=plistlib.dumps(EVERY_VALUE, fmt=plistlib.FMT_BINARY, sort_keys=False))
        with tempfile.TemporaryDirectory(prefix="bundle-privacy-plutil-") as directory:
            for name, data in samples.items():
                with self.subTest(name=name):
                    path = Path(directory) / "Info.plist"
                    path.write_bytes(data)
                    printed = subprocess.run(["plutil", "-convert", "xml1", "-o", "-", str(path)],
                                             capture_output=True, text=True).stdout
                    if name == "NUL" and printed == "":
                        # The view follows macOS 26's plutil, which prints a string with NUL; an older plutil prints
                        # nothing for it, so only this sample has no reference on such a Mac.
                        self.skipTest("this macOS's plutil prints nothing for a string with NUL (before macOS 26)")
                    self.assertEqual(cbp.plist_xml(data), printed)

    def test_values_only_the_xml_view_decodes_still_fail(self):
        # An integer has no printable bytes, and a UTF-16 value outside ASCII reads only decoded: with an object table
        # that doesn't validate, the XML view is the one text that holds them.
        plists = self.odd_plists()
        for word, name in (("8443", "integer"), ("\u5f20\u4e09", "UTF-16")):
            with self.subTest(name=name):
                self.assertEqual(cbp.plist_references(plists[name]), ([], []))
                code, output = self.scan(plists[name], (word,))
                self.assertNotEqual(code, 0)
                self.assertIn("private value (%d chars)" % len(word), output)
                self.assertNotIn(word, output)


class MachOSignatureTests(unittest.TestCase):
    @staticmethod
    def thin(body=b"visible-code", signature=b"certificate-placeholder", *, wide=True, endian="<", tail=b""):
        magic = 0xFEEDFACF if wide else 0xFEEDFACE
        header = struct.pack(endian + "7I", magic, 0, 0, 2, 1, 16, 0)
        if wide:
            header += struct.pack(endian + "I", 0)
        blob = struct.pack(">II", 0xFADE0B01, 8 + len(signature)) + signature
        superblob = struct.pack(">IIIII", 0xFADE0CC0, 20 + len(blob), 1, 0x10000, 20) + blob
        offset = len(header) + 16 + len(body)
        command = struct.pack(endian + "4I", 0x1D, 16, offset, len(superblob))
        return header + command + body + superblob + tail

    @staticmethod
    def fat(slices, *, wide=False, endian=">"):
        count = len(slices)
        entry_size = 32 if wide else 20
        offset = 8 + entry_size * count
        entries = []
        for slice_data in slices:
            fields = (0, 0, offset, len(slice_data), 0)
            entries.append(struct.pack(endian + ("IIQQII" if wide else "5I"), *(fields + (0,) if wide else fields)))
            offset += len(slice_data)
        header = struct.pack(endian + "II", 0xCAFEBABF if wide else 0xCAFEBABE, count)
        return header + b"".join(entries) + b"".join(slices)

    def read_texts(self, data):
        with tempfile.TemporaryDirectory(prefix="macho-signature-test-") as directory:
            path = Path(directory) / "binary"
            path.write_bytes(data)
            return list(cbp.texts(str(path)))

    def test_thin_32_and_64_bit_signatures_both_byte_orders(self):
        for wide in (False, True):
            for endian in ("<", ">"):
                with self.subTest(wide=wide, endian=endian):
                    texts = self.read_texts(self.thin(wide=wide, endian=endian))
                    self.assertTrue(any("visible-code" in text for text in texts))
                    self.assertFalse(any("certificate-placeholder" in text for text in texts))

    def test_each_universal_slice_is_scanned_without_its_signature(self):
        for wide in (False, True):
            for endian in ("<", ">"):
                with self.subTest(wide=wide, endian=endian):
                    data = self.fat([self.thin(b"first-private-value"), self.thin(b"second-private-value", wide=False)],
                                    wide=wide, endian=endian)
                    texts = self.read_texts(data)
                    self.assertIn("first-private-value", texts)
                    self.assertIn("second-private-value", texts)
                    self.assertFalse(any("certificate-placeholder" in text for text in texts))

    def test_trailing_slice_and_file_data_is_not_hidden(self):
        data = self.fat([self.thin(tail=b"slice-private-value"), self.thin(wide=False)]) + b"file-private-value"
        texts = self.read_texts(data)
        self.assertIn("slice-private-value", texts)
        self.assertIn("file-private-value", texts)

    def test_signature_padding_is_still_scanned(self):
        data = bytearray(self.thin(tail=b"padding-private-value"))
        signature_size = struct.unpack_from("<I", data, 44)[0]
        struct.pack_into("<I", data, 44, signature_size + len(b"padding-private-value"))
        self.assertIn("padding-private-value", self.read_texts(bytes(data)))

    def test_bad_signature_commands_are_not_excluded(self):
        original = self.thin(signature=b"private-signature-value")
        mutations = ((36, 8), (40, 0), (40, len(original) + 1), (44, len(original) + 1))
        for offset, value in mutations:
            with self.subTest(offset=offset, value=value):
                data = bytearray(original)
                struct.pack_into("<I", data, offset, value)
                self.assertFalse(cbp.signature_ranges(bytes(data)))
                self.assertTrue(any("private-signature-value" in text for text in self.read_texts(bytes(data))))

    def test_bad_superblob_is_not_excluded(self):
        original = self.thin(signature=b"private-signature-value")
        start = struct.unpack_from("<I", original, 40)[0]
        for offset, value in ((start, 0), (start + 4, len(original) + 1), (start + 8, 100),
                              (start + 16, 0), (start + 24, len(original) + 1)):
            with self.subTest(offset=offset):
                data = bytearray(original)
                struct.pack_into(">I", data, offset, value)
                self.assertFalse(cbp.signature_ranges(bytes(data)))
                self.assertTrue(any("private-signature-value" in text for text in self.read_texts(bytes(data))))

    def test_overlapping_or_out_of_bounds_slices_are_not_excluded(self):
        original = self.fat([self.thin(signature=b"first-private-signature"), self.thin(signature=b"second-private-signature")])
        first_offset = struct.unpack_from(">I", original, 16)[0]
        for offset, value in ((16, 0), (20, len(original) + 1), (36, first_offset)):
            with self.subTest(offset=offset):
                data = bytearray(original)
                struct.pack_into(">I", data, offset, value)
                self.assertFalse(cbp.signature_ranges(bytes(data)))
                texts = self.read_texts(bytes(data))
                self.assertTrue(any("first-private-signature" in text for text in texts))
                self.assertTrue(any("second-private-signature" in text for text in texts))

    def test_truncated_inputs_never_skip_or_crash(self):
        data = self.fat([self.thin(), self.thin(wide=False)])
        for length in range(len(data)):
            with self.subTest(length=length):
                self.assertEqual(cbp.signature_ranges(data[:length]), [])


class LzfsePrivacyTests(unittest.TestCase):
    address = str(ipaddress.ip_address(0x0A63584D))

    @staticmethod
    def _encode_lzfse(payload: bytes) -> bytes:
        result = subprocess.run(["compression_tool", "-encode", "-a", "lzfse"], input=payload, capture_output=True)
        if result.returncode != 0:
            raise RuntimeError(result.stderr.decode(errors="replace"))
        return result.stdout

    def scan(self, data: bytes, words=(), filename="Metadata.actionsdata", *, whole_short=False, config=None):
        with tempfile.TemporaryDirectory(prefix="bundle-privacy-lzfse-") as directory:
            path = Path(directory) / filename
            path.write_bytes(data)
            output = io.StringIO()
            argv = ["check_bundle_privacy.py"] + (["--whole-short"] if whole_short else []) + [directory]
            with patch.object(sys, "argv", argv), \
                    patch.object(cbp.pc, "module_paths", return_value=None), \
                    patch.object(cbp.pc, "terms", return_value=(words, set())), \
                    patch.object(cbp.persona_config, "load", return_value=config or {}), redirect_stdout(output):
                try:
                    cbp.main()
                except SystemExit as error:
                    return error.code, output.getvalue()
            return 0, output.getvalue()

    def test_non_lzfse_bvx_prefixed_file_is_still_scanned(self):
        code, output = self.scan(b"bvx_plain " + self.address.encode() + b" " + EMAIL.encode())
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)
        self.assertIn("email", output)

        code_clean, output_clean = self.scan(b"bvx_plain totally safe text")
        self.assertEqual(code_clean, 0, output_clean)

    def test_corrupt_lzfse_magic_file_fails_closed_and_scans_raw_bytes(self):
        code, output = self.scan(b"bvx2not-valid-lzfse " + self.address.encode())
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)
        self.assertIn("unreadable lzfse stream", output)

        code2, output2 = self.scan(b"bvx2" + bytes(range(64)))
        self.assertNotEqual(code2, 0)
        self.assertIn("unreadable lzfse stream", output2)

        # Crafted magic flood must not trigger quadratic subprocess spawning.
        with patch.object(cbp.subprocess, "Popen") as popen:
            code3, output3 = self.scan(b"bvx-\x00\x00\x00\x00bvx$" + b"bvx2" * 200)
        self.assertNotEqual(code3, 0)
        self.assertIn("unreadable lzfse stream", output3)
        self.assertEqual(popen.call_count, 0)

    @unittest.skipUnless(shutil.which("compression_tool"), "macOS compression_tool required")
    def test_valid_lzfse_decodes_compressed_and_trailing_and_concatenated_streams(self):
        # Valid empty LZFSE stream (bvx- with n_raw=0 + bvx$) must pass cleanly without false failure.
        empty_stream = self._encode_lzfse(b"")
        code, output = self.scan(empty_stream)
        self.assertEqual(code, 0, output)

        # Valid stream containing literal b"bvx$bvx2corrupt" inside payload must not false-fail.
        tricky_stream = self._encode_lzfse(b"harmless prefix bvx$bvx2corrupt suffix")
        code, output = self.scan(tricky_stream)
        self.assertEqual(code, 0, output)

        clean_stream = self._encode_lzfse(b"safe public metadata " * 400)
        self.assertEqual(clean_stream[:4], b"bvx2")
        code, output = self.scan(clean_stream)
        self.assertEqual(code, 0, output)

        # Genuinely bvx2-compressed secret where raw bytes do NOT contain the plaintext IP.
        secret_payload = b"".join(f"entry-{i:04d}: endpoint={self.address} pad={i % 97:02d}\n".encode() for i in range(450))
        secret_stream = self._encode_lzfse(secret_payload)
        self.assertEqual(secret_stream[:4], b"bvx2")
        self.assertNotIn(self.address.encode(), secret_stream)
        code, output = self.scan(secret_stream)
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)

        # Decode once per file in main() (not duplicated across modes=(False, True)).
        real_popen = cbp.subprocess.Popen
        with patch.object(cbp.subprocess, "Popen", wraps=real_popen) as popen:
            code, output = self.scan(clean_stream)
        self.assertEqual(code, 0, output)
        self.assertEqual(popen.call_count, 1)

        # Trailing plaintext appended after valid LZFSE bvx$ end-of-stream marker.
        code, output = self.scan(clean_stream + b"trailing " + self.address.encode())
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)

        # Second LZFSE stream concatenated after a clean first stream.
        code, output = self.scan(clean_stream + secret_stream)
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)

        # Padded second LZFSE stream after bvx$ end-of-stream marker.
        code, output = self.scan(clean_stream + b"X" + secret_stream)
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)

        # Corrupt trailing stream (both immediate and padded) fails closed consistently.
        for suffix in (b"bvx2corrupt", b"X" + b"bvx2corrupt"):
            with self.subTest(suffix=suffix):
                code, output = self.scan(clean_stream + suffix)
                self.assertNotEqual(code, 0)
                self.assertIn("unreadable lzfse stream", output)

        # Stream starting with empty bvx$ marker followed by a compressed secret stream.
        code, output = self.scan(b"bvx$" + secret_stream)
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)

        # Nested LZFSE-in-LZFSE must be decoded recursively (and excessive depth fails closed).
        nested_stream = self._encode_lzfse(secret_stream)
        self.assertNotIn(self.address.encode(), nested_stream)
        code, output = self.scan(nested_stream)
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)

        deep = clean_stream
        for _ in range(cbp.LZFSE_MAX_DEPTH + 1):
            deep = self._encode_lzfse(deep)
        code, output = self.scan(deep)
        self.assertNotEqual(code, 0)
        self.assertIn("unreadable lzfse stream", output)

        # Compressed binary plist inside LZFSE (genuinely bvx2-compressed, no plaintext IP in stream).
        bplist_raw = plistlib.dumps(
            {f"endpoint_{i:04d}": f"{self.address}:{i}" for i in range(450)},
            fmt=plistlib.FMT_BINARY,
        )
        bplist_stream = self._encode_lzfse(bplist_raw)
        self.assertEqual(bplist_stream[:4], b"bvx2")
        self.assertNotIn(self.address.encode(), bplist_stream)
        code, output = self.scan(bplist_stream)
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)

        # LZFSE embedded inside a binary plist <data> value.
        outer_bplist = plistlib.dumps({"blob": secret_stream}, fmt=plistlib.FMT_BINARY)
        self.assertNotIn(self.address.encode(), outer_bplist)
        code, output = self.scan(outer_bplist, filename="Info.plist")
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)

        # Shared refs to identical LZFSE <data> objects in a bplist must deduplicate and never exhaust stream budget.
        shared_refs_bplist = plistlib.dumps([clean_stream] * 20, fmt=plistlib.FMT_BINARY)
        with patch.object(cbp.subprocess, "Popen", wraps=real_popen) as popen:
            code, output = self.scan(shared_refs_bplist, filename="Shared.plist")
        self.assertEqual(code, 0, output)
        self.assertEqual(popen.call_count, 1)

        # Nested bplist-in-bplist containing LZFSE must be decoded (and excessive bplist nesting fails closed).
        nested_bplist = plistlib.dumps({"inner": outer_bplist}, fmt=plistlib.FMT_BINARY)
        self.assertNotIn(self.address.encode(), nested_bplist)
        code, output = self.scan(nested_bplist, filename="Nested.plist")
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)

        deep_bplist = plistlib.dumps({"blob": clean_stream}, fmt=plistlib.FMT_BINARY)
        for _ in range(cbp.LZFSE_MAX_DEPTH + 1):
            deep_bplist = plistlib.dumps({"wrap": deep_bplist}, fmt=plistlib.FMT_BINARY)
        code, output = self.scan(deep_bplist, filename="Deep.plist")
        self.assertNotEqual(code, 0)
        self.assertIn("unreadable lzfse stream", output)

        # Unreferenced <data> object in a bplist00 object table (not reachable from root) must still be decoded.
        # Object 0 (root): empty string ""; Object 1 (unreferenced): <data> containing secret_stream.
        length_bytes = len(secret_stream).to_bytes(2, "big")
        obj0 = b"\x50"
        obj1 = b"\x4f\x11" + length_bytes + secret_stream
        body = b"bplist00" + obj0 + obj1
        off0, off1 = 8, 8 + len(obj0)
        table_offset = len(body)
        offset_table = struct.pack(">HH", off0, off1)
        trailer = struct.pack(">6xBBQQQ", 2, 1, 2, 0, table_offset)
        unreferenced_bplist = body + offset_table + trailer
        self.assertNotIn(self.address.encode(), unreferenced_bplist)
        code, output = self.scan(unreferenced_bplist, filename="Unref.plist")
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)

        # LZFSE embedded inside a --whole-short gzip member.
        gz_embedded = b"ELF-stub" + gzip.compress(secret_stream)
        self.assertNotIn(self.address.encode(), gz_embedded)
        code, output = self.scan(gz_embedded, filename="personad", whole_short=True)
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)

        # --whole-short LZFSE(gzip(secret)) must also be decoded and scanned.
        lzfse_of_gzip = self._encode_lzfse(gzip.compress(secret_payload))
        self.assertNotIn(self.address.encode(), lzfse_of_gzip)
        code, output = self.scan(lzfse_of_gzip, filename="payload.lzfse", whole_short=True)
        self.assertNotEqual(code, 0)
        self.assertIn("private IP", output)

        # Cumulative byte budget across concatenated streams in one file fails closed.
        part = self._encode_lzfse(b"B" * 40_000)
        with patch.object(cbp, "LZFSE_OUTPUT_LIMIT", 64 * 1024):
            code, output = self.scan(part + part)
            self.assertNotEqual(code, 0)
            self.assertIn("unreadable lzfse stream", output)

        # Decompression bomb exceeding LZFSE_OUTPUT_LIMIT fails closed without OOM.
        bomb = self._encode_lzfse(b"A" * 200_000)
        with patch.object(cbp, "LZFSE_OUTPUT_LIMIT", 64 * 1024):
            with self.assertRaises(cbp.LzfseDecodeError):
                list(cbp.decode_lzfse_streams(bomb, limit=64 * 1024))
            code, output = self.scan(bomb)
            self.assertNotEqual(code, 0)
            self.assertIn("unreadable lzfse stream", output)

        # Runtime stdout cap also catches a deceptive/oversized decoder output stream.
        with patch.object(cbp, "LZFSE_OUTPUT_LIMIT", 64 * 1024):
            with self.assertRaises(cbp.LzfseDecodeError):
                cbp._run_lzfse_decode(bomb, limit=64 * 1024)

        # In-memory snapshot must decode `data` without reading `path` from disk.
        texts = list(cbp.texts("/nonexistent/archive-member/Metadata.actionsdata", secret_stream))
        self.assertTrue(any(self.address in t for t in texts))

    # A made-up bundle id, a made-up private word that is a piece of it, and one that is not.
    BUNDLE_ID = "org.example.quillmoss"
    PIECE = "quillmoss"
    OTHER = "fernquartz"

    def nlu_stream(self, tail=b""):
        """App Intents NLU-like text, small enough for LZVN: the id's shared prefix becomes a match and its tail a
        literal, so the compressed bytes hold the piece but not the whole id (#19350)."""
        payload = ("intent org.example.shared.alpha; intent org.example.shared.beta; "
                   "app %s.Search; app %s.Open" % (self.BUNDLE_ID, self.BUNDLE_ID)).encode() + tail
        stream = self._encode_lzfse(payload)
        self.assertEqual(stream[:4], b"bvxn")
        self.assertIn(self.PIECE.encode(), stream)
        self.assertNotIn(self.BUNDLE_ID.encode(), stream)
        return stream

    @staticmethod
    def _bvx2_with_skipped_bytes(stream, extra):
        """compression_tool decodes a bvx2 block with extra bytes at the start of its literal payload, skipping them."""
        n_raw, v0, v1, v2 = struct.unpack_from("<IQQQ", stream, 4)
        header = v2 & 0xFFFFFFFF
        n_literal_payload = (v0 >> 20) & 0xFFFFF
        v0 = (v0 & ~(0xFFFFF << 20)) | ((n_literal_payload + len(extra)) << 20)
        return b"bvx2" + struct.pack("<IQQQ", n_raw, v0, v1, v2) + stream[32:header] + extra + stream[header:]

    @unittest.skipUnless(shutil.which("compression_tool"), "macOS compression_tool required")
    def test_pieces_of_the_bundle_id_in_compressed_bytes_are_judged_on_the_decoded_text(self):
        config = {"app": {"bundle_id": self.BUNDLE_ID}}
        words = (self.PIECE, self.OTHER)
        piece_hit = "private value (%d chars)" % len(self.PIECE)
        stream = self.nlu_stream()
        code, output = self.scan(stream, words, filename="nlu.lzfse", config=config)
        self.assertEqual(code, 0, output)

        # Without the id configured, the decoded text itself holds the word.
        code, output = self.scan(stream, words, filename="nlu.lzfse")
        self.assertNotEqual(code, 0)
        self.assertIn(piece_hit, output)

        # The word in the decoded text outside the id.
        code, output = self.scan(self.nlu_stream(b"; owner " + self.PIECE.encode()), words, filename="nlu.lzfse",
                                 config=config)
        self.assertNotEqual(code, 0)
        self.assertIn(piece_hit, output)

        # The word appended after the stream's end, or between two streams.
        for data in (stream + b" " + self.PIECE.encode(), stream + b" gap " + self.PIECE.encode() + b" " + stream):
            with self.subTest(data=len(data)):
                code, output = self.scan(data, words, filename="nlu.lzfse", config=config)
                self.assertNotEqual(code, 0)
                self.assertIn(piece_hit, output)
                self.assertNotIn("unreadable lzfse stream", output)

        # A stream that doesn't decode fails closed, and its compressed bytes are scanned for every value again.
        n_raw, n_payload = struct.unpack_from("<II", stream, 4)
        junk = b"padding"
        broken = (b"bvxn" + struct.pack("<II", n_raw, n_payload + len(junk)) + stream[12:12 + n_payload] + junk
                  + b"bvx$")
        with self.assertRaises(cbp.LzfseDecodeError):
            cbp._run_lzfse_decode(broken)
        code, output = self.scan(broken, words, filename="nlu.lzfse", config=config)
        self.assertNotEqual(code, 0)
        self.assertIn("unreadable lzfse stream", output)
        self.assertIn(piece_hit, output)

        # Bytes the decoder skips: a value its decoded text lacks, IP addresses and emails are still looked for.
        clean_payload = b"safe public metadata " * 400
        clean = self._encode_lzfse(clean_payload)
        self.assertEqual(clean[:4], b"bvx2")
        for extra, kind in ((b" " + self.OTHER.encode() + b" ", "private value (%d chars)" % len(self.OTHER)),
                            (b" " + self.address.encode() + b" ", "private IP"),
                            (b" " + EMAIL.encode() + b" ", "email")):
            with self.subTest(kind=kind):
                hidden = self._bvx2_with_skipped_bytes(clean, extra)
                self.assertEqual(cbp._run_lzfse_decode(hidden), clean_payload)
                code, output = self.scan(hidden, words, filename="nlu.lzfse", config=config)
                self.assertNotEqual(code, 0)
                self.assertIn(kind, output)
                self.assertNotIn("unreadable lzfse stream", output)

    def test_missing_compression_tool_fails_closed_on_lzfse_magic(self):
        # Header-valid non-empty literal stream reaches Popen and fails closed when compression_tool is absent.
        valid_literal = b"bvx-" + struct.pack("<I", 5) + b"hello" + b"bvx$"
        with patch.object(cbp.subprocess, "Popen", side_effect=FileNotFoundError("compression_tool")):
            code, output = self.scan(valid_literal)
        self.assertNotEqual(code, 0)
        self.assertIn("unreadable lzfse stream", output)


if __name__ == "__main__":
    unittest.main()
