import hashlib
import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

SCRIPT = Path(__file__).with_name('release-artifact.py')
SPEC = importlib.util.spec_from_file_location('release_artifact', SCRIPT)
ARTIFACT = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(ARTIFACT)


class ReleaseArtifactTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.directory = Path(self.temp.name)
        self.commit = 'a' * 40
        self.write_package('1.2.3')

    def write_package(self, version):
        self.version = version
        self.archive = self.directory / f'webfile-{version}-linux-amd64.tar.gz'
        self.archive.write_bytes(b'tested package bytes')
        self.checksum = Path(str(self.archive) + '.sha256')
        self.write_checksum()

    def write_checksum(self):
        value = hashlib.sha256(self.archive.read_bytes()).hexdigest()
        self.checksum.write_text(f'{value}  {self.archive.name}\n')

    def command(self, operation, commit=None):
        return subprocess.run([
            sys.executable, str(SCRIPT), operation, '--directory', str(self.directory),
            '--version', self.version, '--commit', commit or self.commit,
        ], capture_output=True, text=True)

    def test_tested_package_round_trip(self):
        self.assertEqual(self.command('create').returncode, 0)
        self.assertEqual(self.command('verify').returncode, 0)
        manifest = json.loads((self.directory / 'release-candidate.json').read_text())
        self.assertEqual(manifest['commit'], self.commit)
        self.assertEqual(manifest['version'], self.version)

    def test_rc_provenance_requires_the_exact_version_and_commit(self):
        self.write_package('1.20.0-rc.1')
        self.assertEqual(self.command('create').returncode, 0)
        self.assertEqual(self.command('verify').returncode, 0)
        self.assertNotEqual(self.command('verify', 'b' * 40).returncode, 0)
        for other in ('1.20.0', '1.20.0-rc.2'):
            with self.subTest(version=other):
                self.write_package(other)
                result = self.command('verify')
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('provenance', result.stderr)

    def test_check_version_accepts_stable_and_numbered_rc_tags(self):
        for version, allowed in [
            ('1.20.0', True), ('1.20.0-rc.1', True), ('1.20.0-rc.12', True),
            ('v1.20.0-rc.1', False), ('1.20.0-beta.1', False), ('1.20.0-rc', False),
            ('1.20.0-rc.0', False), ('1.20.0-rc.01', False), ('1.20.0-rc.1+build', False),
            ('1.20.0-rc.1/asset', False),
        ]:
            with self.subTest(version=version):
                result = subprocess.run([sys.executable, str(SCRIPT), 'check-version', '--version', version],
                                        capture_output=True, text=True)
                self.assertEqual(result.returncode == 0, allowed, result.stderr)

    def test_different_commit_cannot_be_published(self):
        self.assertEqual(self.command('create').returncode, 0)
        result = self.command('verify', 'b' * 40)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('provenance', result.stderr)

    def test_modified_package_and_rewritten_checksum_cannot_be_published(self):
        self.assertEqual(self.command('create').returncode, 0)
        self.archive.write_bytes(b'replacement package bytes')
        self.write_checksum()
        result = self.command('verify')
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('provenance', result.stderr)

    def test_wrong_recorded_version_cannot_be_published(self):
        self.assertEqual(self.command('create').returncode, 0)
        path = self.directory / 'release-candidate.json'
        record = json.loads(path.read_text())
        record['version'] = '9.9.9'
        path.write_text(json.dumps(record))
        self.assertNotEqual(self.command('verify').returncode, 0)

    def test_only_completed_successful_main_validation_matches(self):
        good = {'id': 10, 'head_sha': self.commit, 'head_branch': 'main',
                'event': 'push', 'status': 'completed', 'conclusion': 'success'}
        for changes in [{'head_sha': 'b' * 40}, {'head_branch': 'feature'},
                        {'event': 'pull_request'}, {'status': 'in_progress'},
                        {'conclusion': 'failure'}, {'conclusion': 'cancelled'}]:
            with self.subTest(changes=changes), self.assertRaises(ValueError):
                ARTIFACT.select_run({'workflow_runs': [good | changes]}, self.commit)
        manual = good | {'id': 11, 'event': 'workflow_dispatch'}
        self.assertEqual(ARTIFACT.select_run({'workflow_runs': [good, manual]}, self.commit), 11)

    def test_bad_checksum_missing_record_and_invalid_identity_are_rejected(self):
        self.assertNotEqual(self.command('verify').returncode, 0)
        self.checksum.write_text('incorrect checksum\n')
        self.assertNotEqual(self.command('create').returncode, 0)
        for version, commit in [('1.2.3', 'short'), ('../escape', self.commit), ('v1.2.3', self.commit)]:
            with self.assertRaises(ValueError):
                ARTIFACT.manifest(self.directory, version, commit)

    def stage_draft(self, releases):
        manifest = ARTIFACT.manifest(self.directory, self.version, self.commit)
        response = subprocess.CompletedProcess([], 0, stdout=json.dumps([releases]))
        with patch.object(ARTIFACT.subprocess, 'run', return_value=response) as run:
            ARTIFACT.stage_draft(self.directory, manifest, 'example/webfile')
        return [call.args[0] for call in run.call_args_list[1:]]

    def existing_release(self, *, draft=True, target=None):
        return {
            'tag_name': self.version, 'draft': draft, 'target_commitish': target or self.commit,
            'prerelease': ARTIFACT.is_release_candidate(self.version),
            'html_url': f'https://github.com/example/webfile/releases/tag/{self.version}',
            'assets': [{'name': file.name, 'state': 'uploaded',
                        'digest': 'sha256:' + ARTIFACT.digest(file)} for file in (self.archive, self.checksum)],
        }

    def test_creates_draft_with_verified_tag_and_tested_assets(self):
        self.assertEqual(self.stage_draft([]), [[
            'gh', 'release', 'create', self.version, str(self.archive), str(self.checksum),
            '--repo', 'example/webfile', '--draft', '--verify-tag', '--target', self.commit,
            '--notes-file', 'releases/RELEASE_NOTES_1.2.3.md', '--title', 'WebFile 1.2.3',
        ]])

    def test_creates_unpublished_rc_with_tested_assets_and_resumes_it(self):
        self.write_package('1.20.0-rc.1')
        self.assertEqual(self.stage_draft([]), [[
            'gh', 'release', 'create', self.version, str(self.archive), str(self.checksum),
            '--repo', 'example/webfile', '--draft', '--verify-tag', '--target', self.commit,
            '--notes-file', 'releases/RELEASE_NOTES_1.20.0-rc.1.md', '--title', 'WebFile 1.20.0-rc.1',
            '--prerelease', '--latest=false',
        ]])
        release = self.existing_release()
        release['assets'].pop()
        self.assertEqual(self.stage_draft([release]), [[
            'gh', 'release', 'upload', self.version, str(self.checksum), '--repo', 'example/webfile',
        ]])
        release['prerelease'] = False
        with self.assertRaisesRegex(ValueError, 'wrong prerelease status'):
            self.stage_draft([release])

    def test_keeps_matching_assets_and_resumes_an_incomplete_draft(self):
        release = self.existing_release(target='main')
        self.assertEqual(self.stage_draft([release]), [])
        release['assets'].pop()
        self.assertEqual(self.stage_draft([release]), [[
            'gh', 'release', 'upload', self.version, str(self.checksum), '--repo', 'example/webfile',
        ]])

    def test_leaves_a_published_release_untouched(self):
        self.assertEqual(self.stage_draft([self.existing_release(draft=False)]), [])

    def test_retries_empty_starter_asset_in_draft(self):
        release = self.existing_release()
        release['assets'][1] = {'id': 31, 'name': self.checksum.name, 'state': 'starter', 'size': 0}
        self.assertEqual(self.stage_draft([release]), [
            ['gh', 'api', '--method', 'DELETE', 'repos/example/webfile/releases/assets/31'],
            ['gh', 'release', 'upload', self.version, str(self.checksum), '--repo', 'example/webfile'],
        ])
        release['assets'][1]['size'] = 1
        with self.assertRaisesRegex(ValueError, 'does not match'):
            self.stage_draft([release])

    def test_rejects_conflicting_existing_draft(self):
        mismatched_target = self.existing_release(target='b' * 40)
        mismatched_asset = self.existing_release()
        mismatched_asset['assets'][1]['digest'] = 'sha256:wrong'
        for draft in (mismatched_target, mismatched_asset):
            with self.subTest(draft=draft), self.assertRaisesRegex(ValueError, 'existing draft'):
                self.stage_draft([draft])

    def test_prepare_draft_checks_provenance_before_contacting_github(self):
        self.assertEqual(self.command('create').returncode, 0)
        argv = [str(SCRIPT), 'prepare-draft', '--directory', str(self.directory),
                '--version', self.version, '--commit', 'b' * 40, '--repository', 'example/webfile']
        with patch.object(sys, 'argv', argv), patch.object(ARTIFACT, 'stage_draft') as stage:
            with self.assertRaisesRegex(ValueError, 'provenance'):
                ARTIFACT.main()
            stage.assert_not_called()


if __name__ == '__main__':
    unittest.main()
