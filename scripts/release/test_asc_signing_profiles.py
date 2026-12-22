"""Signing preflight and export use the same configured account resource names, without live Apple requests."""
import base64
import contextlib
import importlib.util
import io
from pathlib import Path
import sys
import tempfile
import types
import unittest
from unittest.mock import Mock, patch

ROOT = Path(__file__).resolve().parents[2]


def load_module(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class SigningProfileTests(unittest.TestCase):
    def signing(self, cfg):
        config = load_module('signing_config_under_test', ROOT / 'scripts/persona_config.py')
        asc = types.ModuleType('asc')
        asc.CONFIG = cfg
        asc.BUNDLE_ID = cfg['app']['bundle_id']
        asc.APIError = RuntimeError
        asc.create = Mock(side_effect=AssertionError('no live Apple writes'))
        asc.get_all = Mock(side_effect=AssertionError('no live Apple reads'))
        asc.request = Mock(side_effect=AssertionError('no live Apple requests'))
        with patch.dict(sys.modules, {'asc': asc, 'persona_config': config}), patch.object(sys, 'path', list(sys.path)):
            return load_module('signing_under_test', ROOT / 'scripts/release/asc_signing.py'), config, asc

    def test_check_uses_export_mapping_without_account_writes(self):
        bid = 'com.example.persona'
        names = {bid: 'Existing Production', bid + '.notify': 'Notification Distribution'}
        cfg = {'app': {'bundle_id': bid}, 'app_store': {'provisioning_profiles': names}}
        signing, config, asc = self.signing(cfg)
        self.assertEqual({key: values[1] for key, values in signing.TARGETS.items()},
                         config.provisioning_profiles(cfg))
        with patch.object(signing, 'certificate', return_value='certificate'), \
                patch.object(signing, 'bundle_id', side_effect=lambda identifier, *_: identifier), \
                patch.object(signing, 'ensure_capability'), patch.object(signing, 'profile') as profile, \
                patch.object(sys, 'argv', ['asc_signing.py', '--check']), contextlib.redirect_stdout(io.StringIO()):
            signing.main()
        self.assertEqual(profile.call_count, 6)
        expected_groups = {
            bid: config.app_group(cfg),
            bid + '.liveactivity': config.app_group(cfg),
            bid + '.watchkitapp': config.watch_app_group(cfg),
            config.watch_widget_bundle_id(cfg): config.watch_app_group(cfg),
            bid + '.notify': None,
            bid + '.share': None,
        }
        self.assertEqual({call.args[0] for call in profile.call_args_list}, set(expected_groups))
        for call in profile.call_args_list:
            self.assertEqual(call.args[1], config.provisioning_profiles(cfg)[call.args[0]])
            self.assertEqual(call.kwargs['group'], expected_groups[call.args[0]])
            self.assertIs(call.kwargs['check_only'], True)
        asc.create.assert_not_called()
        asc.request.assert_not_called()
        asc.get_all.assert_not_called()

    def test_custom_development_name_never_reuses_the_store_profile(self):
        bid = 'com.example.persona'
        signing, _, _ = self.signing({'app': {'bundle_id': bid}, 'app_store': {
            'provisioning_profiles': {bid + '.share': 'Share Production'}}})
        with patch.object(signing, 'certificate', side_effect=['distribution-certificate', 'development-certificate']), \
                patch.object(signing, 'bundle_id', return_value='share-resource'), \
                patch.object(signing, 'ensure_capability'), patch.object(signing, 'profile') as profile, \
                patch.object(sys, 'argv', ['asc_signing.py', '--check', '--dev', '--only', bid + '.share']), \
                contextlib.redirect_stdout(io.StringIO()):
            signing.main()
        self.assertEqual(profile.call_count, 2)
        self.assertEqual(profile.call_args_list[0].args[1], 'Share Production')
        self.assertEqual(profile.call_args_list[1].args, ('share-resource', 'Share Production Development',
                                                        'development-certificate', 'IOS_APP_DEVELOPMENT', True))

    def test_only_retains_the_other_targets(self):
        bid = 'com.example.persona'
        signing, _, _ = self.signing({'app': {'bundle_id': bid}, 'app_store': {
            'provisioning_profiles': {bid + '.share': 'Share Production'}}})
        with patch.object(signing, 'certificate', return_value='certificate'), \
                patch.object(signing, 'bundle_id', return_value='share-resource'), \
                patch.object(signing, 'ensure_capability'), patch.object(signing, 'profile') as profile, \
                patch.object(sys, 'argv', ['asc_signing.py', '--check', '--only', bid + '.share']), \
                contextlib.redirect_stdout(io.StringIO()):
            signing.main()
        profile.assert_called_once_with('share-resource', 'Share Production', 'certificate',
                                        check_only=True, group=None)

    def test_only_watch_widget_checks_its_separate_group(self):
        bid = 'com.example.persona'
        widget = bid + '.watchkitapp.complication'
        group = 'group.com.example.wrist'
        signing, _, asc = self.signing({'app': {'bundle_id': bid, 'watch_widget_bundle_id': widget,
                                              'watch_app_group': group},
                                       'app_store': {'provisioning_profiles': {widget: 'Wrist Production'}}})
        with patch.object(signing, 'certificate', return_value='certificate'), \
                patch.object(signing, 'bundle_id', return_value='widget-resource') as bundle, \
                patch.object(signing, 'ensure_capability') as capability, \
                patch.object(signing, 'profile') as profile, \
                patch.object(sys, 'argv', ['asc_signing.py', '--check', '--only', widget]), \
                contextlib.redirect_stdout(io.StringIO()):
            signing.main()
        bundle.assert_called_once_with(widget, 'Persona Watch Widgets', True)
        capability.assert_called_once_with('widget-resource', 'APP_GROUPS', True)
        profile.assert_called_once_with('widget-resource', 'Wrist Production', 'certificate',
                                       check_only=True, group=group)
        asc.create.assert_not_called()
        asc.request.assert_not_called()
        asc.get_all.assert_not_called()

    def test_profile_filters_exact_name_and_type_before_deleting_or_checking(self):
        bid = 'com.example.persona'
        signing, _, asc = self.signing({'app': {'bundle_id': bid}})
        exact_profile = {
            'id': 'prof-exact',
            'attributes': {
                'name': 'Persona App Store',
                'profileType': 'IOS_APP_STORE',
                'profileState': 'ACTIVE',
                'profileContent': base64.b64encode(b'old-exact').decode(),
            },
        }
        prefix_profile = {
            'id': 'prof-prefix',
            'attributes': {
                'name': 'Persona App Store Extra',
                'profileType': 'IOS_APP_STORE',
                'profileState': 'ACTIVE',
                'profileContent': base64.b64encode(b'unrelated-prefix').decode(),
            },
        }
        other_type_profile = {
            'id': 'prof-dev',
            'attributes': {
                'name': 'Persona App Store',
                'profileType': 'IOS_APP_DEVELOPMENT',
                'profileState': 'ACTIVE',
                'profileContent': base64.b64encode(b'unrelated-type').decode(),
            },
        }
        created_bytes = b'new-profile-bytes'
        created_response = {
            'data': {
                'id': 'prof-new',
                'attributes': {
                    'uuid': '11111111-2222-3333-4444-555555555555',
                    'profileContent': base64.b64encode(created_bytes).decode(),
                },
            }
        }
        calls = []

        def fake_request(method, path, body=None):
            calls.append((method, path))
            if method == 'DELETE':
                return {}
            if method == 'POST' and path == '/v1/profiles':
                return created_response
            raise AssertionError((method, path, body))

        with tempfile.TemporaryDirectory() as tmpdir, \
                patch.object(signing, 'PROFILE_DIR', tmpdir), \
                patch.object(signing, 'get_all', return_value=[exact_profile, prefix_profile, other_type_profile]), \
                patch.object(signing, 'request', side_effect=fake_request), \
                contextlib.redirect_stdout(io.StringIO()):
            signing.profile('bid-1', 'Persona App Store', 'cert-1', kind='IOS_APP_STORE', check_only=False)
            installed = Path(tmpdir) / '11111111-2222-3333-4444-555555555555.mobileprovision'
            self.assertEqual(installed.read_bytes(), created_bytes)

        self.assertEqual(calls, [
            ('DELETE', '/v1/profiles/prof-exact'),
            ('POST', '/v1/profiles'),
        ])
        asc.create.assert_not_called()

        # In --check mode, prefix-matching or wrong-type ACTIVE profiles must not satisfy the target check.
        signing.NOT_READY.clear()
        with patch.object(signing, 'get_all', return_value=[prefix_profile, other_type_profile]), \
                patch.object(signing, 'request', side_effect=AssertionError('no writes in check_only')), \
                contextlib.redirect_stdout(io.StringIO()):
            signing.profile('bid-1', 'Persona App Store', 'cert-1', kind='IOS_APP_STORE', check_only=True)
        self.assertEqual(signing.NOT_READY, ['profile Persona App Store: missing or invalid'])


class SiriCallsSigningTests(unittest.TestCase):
    """app.siri_calls (#9290): SIRIKIT and the SiriKit extension's App ID and profile are asked for only with the switch
    on, so the release preflight (`--check`) of a build without it is what it was."""
    bid = 'com.example.persona'
    BEFORE = ['PUSH_NOTIFICATIONS', 'USERNOTIFICATIONS_TIMESENSITIVE', 'HEALTHKIT', 'APP_GROUPS']
    signing = SigningProfileTests.signing

    def run_main(self, signing, argv, bundle_id=lambda identifier, *_: identifier):
        with patch.object(signing, 'certificate', return_value='certificate'), \
                patch.object(signing, 'bundle_id', side_effect=bundle_id) as bundle, \
                patch.object(signing, 'ensure_capability') as capability, patch.object(signing, 'profile') as profile, \
                patch.object(sys, 'argv', ['asc_signing.py'] + argv), contextlib.redirect_stdout(io.StringIO()):
            signing.main()
        return bundle, capability, profile

    def test_off_checks_what_it_always_did(self):
        for value in (None, False, 'true'):
            with self.subTest(value=value):
                app = {'bundle_id': self.bid} if value is None else {'bundle_id': self.bid, 'siri_calls': value}
                signing, _, asc = self.signing({'app': app})
                self.assertEqual(signing.TARGETS[self.bid][2], self.BEFORE)
                self.assertNotIn(self.bid + '.callintents', signing.TARGETS)
                bundle, capability, profile = self.run_main(signing, ['--check'])
                self.assertNotIn('SIRIKIT', {call.args[1] for call in capability.call_args_list})
                self.assertEqual(profile.call_count, 6)
                self.assertEqual(bundle.call_count, 6)
                asc.create.assert_not_called()

    def test_on_checks_sirikit_and_the_extension(self):
        signing, config, asc = self.signing({'app': {'bundle_id': self.bid, 'siri_calls': True}})
        self.assertEqual(signing.TARGETS[self.bid][2], self.BEFORE + ['SIRIKIT'])
        bundle, capability, profile = self.run_main(signing, ['--check'])
        capability.assert_any_call(self.bid, 'SIRIKIT', True)
        bundle.assert_any_call(self.bid + '.callintents', 'Persona Call Intents', True)
        self.assertEqual(profile.call_count, 7)
        extension = [call for call in profile.call_args_list if call.args[0] == self.bid + '.callintents']
        self.assertEqual(len(extension), 1)
        self.assertEqual(extension[0].args[1], 'Persona Call Intents App Store')
        self.assertIsNone(extension[0].kwargs['group'])
        self.assertEqual({key: values[1] for key, values in signing.TARGETS.items()},
                         config.provisioning_profiles({'app': {'bundle_id': self.bid, 'siri_calls': True}}))
        asc.create.assert_not_called()

    def test_the_maintainer_prepares_one_target_at_a_time(self):
        # docs/operations/release.md "Siri calls": SIRIKIT on the app's App ID, then the extension's, each with --only.
        signing, _, _ = self.signing({'app': {'bundle_id': self.bid, 'siri_calls': True}})
        bundle, capability, profile = self.run_main(signing, ['--only', self.bid], bundle_id=lambda *_: 'app-resource')
        bundle.assert_called_once_with(self.bid, 'Persona', False)
        self.assertEqual([call.args[1] for call in capability.call_args_list], self.BEFORE + ['SIRIKIT'])
        self.assertTrue(all(call.args[2] is False for call in capability.call_args_list))
        profile.assert_called_once_with('app-resource', 'Persona App Store', 'certificate', check_only=False,
                                        group=signing.GROUP)
        bundle, capability, profile = self.run_main(signing, ['--only', self.bid + '.callintents'],
                                                    bundle_id=lambda *_: 'extension-resource')
        bundle.assert_called_once_with(self.bid + '.callintents', 'Persona Call Intents', False)
        capability.assert_not_called()
        profile.assert_called_once_with('extension-resource', 'Persona Call Intents App Store', 'certificate',
                                        check_only=False, group=None)


class PruneCiDevelopmentCertificatesTests(unittest.TestCase):
    """#29873: only the exact Xcode/API-minted DEVELOPMENT certificates are ever revoked."""

    def cert(self, cid, ctype, name, expires):
        return {"id": cid, "attributes": {"certificateType": ctype, "name": name, "expirationDate": expires}}

    def signing(self):
        bid = 'com.example.persona'
        return SigningProfileTests.signing(self, {'app': {'bundle_id': bid}})

    def test_revokes_only_old_exact_ci_development_certs_and_keeps_newest_n(self):
        signing, _, asc = self.signing()
        ci_name = 'Apple Development: Created via API'
        certs = [
            self.cert('ci-oldest', 'DEVELOPMENT', ci_name, '2026-12-11T09:13:46.000+00:00'),
            self.cert('ci-mid', 'DEVELOPMENT', ci_name, '2026-12-11T13:18:37.000+00:00'),
            self.cert('ci-newest', 'DEVELOPMENT', ci_name, '2026-12-11T19:00:17.000+00:00'),
            # Never match: owner development, distribution, Mac installer, Developer ID.
            self.cert('owner-dev', 'DEVELOPMENT', 'Apple Development: chyroc chen', '2027-09-05T00:00:00.000+00:00'),
            self.cert('dist', 'DISTRIBUTION', 'Apple Distribution: chyroc chen', '2027-11-21T00:00:00.000+00:00'),
            self.cert('mac', 'MAC_INSTALLER_DISTRIBUTION', 'Mac Installer Distribution: chyroc chen',
                      '2027-10-07T00:00:00.000+00:00'),
            self.cert('devid', 'DEVELOPER_ID_APPLICATION_G2', 'Developer ID Application: chyroc chen',
                      '2031-09-17T00:00:00.000+00:00'),
            # Prefix/lookalike names must not match either.
            self.cert('ci-extra', 'DEVELOPMENT', ci_name + ' (old key)', '2026-12-01T00:00:00.000+00:00'),
        ]
        deleted = []
        with patch.object(signing, 'get_all', return_value=certs), \
                patch.object(signing, 'request',
                             side_effect=lambda method, path: deleted.append((method, path)) or {}) as request, \
                contextlib.redirect_stdout(io.StringIO()):
            stale = signing.prune_ci_development_certificates(keep=2)
        self.assertEqual(stale, ['ci-oldest'])
        self.assertEqual(deleted, [('DELETE', '/v1/certificates/ci-oldest')])
        request.assert_called_once()
        asc.create.assert_not_called()

    def test_keeps_all_when_at_or_below_keep(self):
        signing, _, _ = self.signing()
        ci_name = 'Apple Development: Created via API'
        certs = [self.cert('a', 'DEVELOPMENT', ci_name, '2027-12-11T09:00:00.000+00:00'),
                 self.cert('b', 'DEVELOPMENT', ci_name, '2027-12-11T19:00:00.000+00:00')]
        with patch.object(signing, 'get_all', return_value=certs), \
                patch.object(signing, 'request', side_effect=AssertionError('no delete expected')):
            stale = signing.prune_ci_development_certificates(keep=2)
        self.assertEqual(stale, [])

    def test_check_only_lists_without_deleting(self):
        signing, _, _ = self.signing()
        ci_name = 'Apple Development: Created via API'
        certs = [self.cert('old1', 'DEVELOPMENT', ci_name, '2026-01-01T00:00:00.000+00:00'),
                 self.cert('new1', 'DEVELOPMENT', ci_name, '2027-12-11T19:00:00.000+00:00')]
        with patch.object(signing, 'get_all', return_value=certs), \
                patch.object(signing, 'request', side_effect=AssertionError('check must not delete')):
            stale = signing.prune_ci_development_certificates(keep=1, check_only=True)
        self.assertEqual(stale, ['old1'])

    def test_cli_prune_flag_runs_standalone_without_profile_writes(self):
        signing, _, asc = self.signing()
        with patch.object(signing, 'prune_ci_development_certificates') as prune, \
                patch.object(signing, 'certificate') as cert, \
                patch.object(sys, 'argv', ['asc_signing.py', '--prune-ci-dev-certificates', '--check']), \
                contextlib.redirect_stdout(io.StringIO()):
            signing.main()
        prune.assert_called_once_with(keep=signing.KEEP_CI_DEVELOPMENT_CERTIFICATES, check_only=True)
        cert.assert_not_called()
        asc.create.assert_not_called()
        asc.request.assert_not_called()

    def test_negative_keep_is_rejected_without_revoking_certificates(self):
        signing, _, _ = self.signing()
        for keep, check_only in ((-1, False), (-2, True)):
            with self.subTest(keep=keep, check_only=check_only), \
                    patch.object(signing, 'get_all', side_effect=AssertionError('no API read on invalid keep')), \
                    patch.object(signing, 'request', side_effect=AssertionError('no delete on invalid keep')):
                with self.assertRaises(ValueError):
                    signing.prune_ci_development_certificates(keep=keep, check_only=check_only)

    def test_cli_rejects_negative_missing_or_invalid_flag_values(self):
        signing, _, asc = self.signing()
        bad_argvs = (
            ['asc_signing.py', '--prune-ci-dev-certificates', '--prune-keep', '-1'],
            ['asc_signing.py', '--prune-ci-dev-certificates', '--prune-keep'],
            ['asc_signing.py', '--prune-ci-dev-certificates', '--prune-keep', 'abc'],
            ['asc_signing.py', '--only'],
        )
        for argv in bad_argvs:
            with self.subTest(argv=argv), \
                    patch.object(signing, 'prune_ci_development_certificates',
                                 side_effect=AssertionError('prune must not run on invalid CLI flags')), \
                    patch.object(signing, 'certificate',
                                 side_effect=AssertionError('certificate must not run on invalid CLI flags')), \
                    patch.object(sys, 'argv', argv):
                with self.assertRaises(SystemExit) as raised:
                    signing.main()
                self.assertNotEqual(raised.exception.code, 0)
        asc.create.assert_not_called()
        asc.request.assert_not_called()


if __name__ == '__main__':
    unittest.main()
