"""Check browser-runner orchestration and diagnostics without building or serving WebFile."""
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

RUNNER = Path(__file__).resolve().with_name('validate-browser.sh')
BALANCER = RUNNER.with_name('balance-browser-shards.py')
REPOSITORY = RUNNER.parent.parent


class BrowserValidationTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix='webfile-browser-runner-test-')
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        (self.root / 'scripts').mkdir()
        (self.root / 'web' / 'test-results').mkdir(parents=True)
        (self.root / 'backend').mkdir()
        shutil.copyfile(RUNNER, self.root / 'scripts' / 'validate-browser.sh')
        shutil.copyfile(BALANCER, self.root / 'scripts' / BALANCER.name)
        shutil.copyfile(REPOSITORY / 'webfile.dev.json', self.root / 'webfile.dev.json')
        self.unrelated = self.root / 'web' / 'test-results' / 'previous-run.txt'
        self.unrelated.write_text('preserve previous diagnostics')
        commands = self.root / 'commands'
        commands.mkdir()

        def executable(name, source):
            path = commands / name
            path.write_text('#!/usr/bin/python3\n' + source)
            path.chmod(0o755)

        executable('npm', '''import os, sys
with open(os.environ['TEST_BROWSER_BUILDS'], 'a') as log:
    log.write('frontend\\n')
sys.exit(1 if os.environ.get('TEST_BROWSER_BUILD_FAIL') else 0)
''')
        executable('curl', '')
        executable('go', '''import os, pathlib, sys
with open(os.environ['TEST_BROWSER_BUILDS'], 'a') as log:
    log.write('server\\n')
output = pathlib.Path(sys.argv[sys.argv.index('-o') + 1])
output.write_text('#!/bin/sh\\nexec /bin/sleep 60\\n')
output.chmod(0o755)
''')
        executable('npx', '''import json, os, pathlib, sys, time
project = next(a.split('=', 1)[1] for a in sys.argv if a.startswith('--project='))
record = {'args': sys.argv[1:], 'report': os.environ['PLAYWRIGHT_JSON_OUTPUT_FILE'],
          'prefix': os.environ.get('WEBFILE_E2E_PREFIX', ''),
          'url': os.environ['WEBFILE_E2E_BASE_URL'], 'project': project,
          'worker_state': os.environ['WEBFILE_DEV_WORKER_STATE_DIR']}
with open(os.environ['TEST_BROWSER_CALLS'], 'a') as log:
    log.write(json.dumps(record) + '\\n')
output = next((a.split('=', 1)[1] for a in sys.argv if a.startswith('--output=')), 'test-results')
pathlib.Path(output).mkdir(parents=True, exist_ok=True)
pathlib.Path(output, 'marker.txt').write_text(record['prefix'] or 'main')
pathlib.Path(record['report']).write_text('{}')
phase = 'prefix' if record['prefix'] else 'main'
if phase == 'main' and os.environ.get('TEST_BROWSER_REQUIRE_OVERLAP'):
    ready = pathlib.Path(os.environ['TEST_BROWSER_CALLS']).parent
    (ready / f'{project}.ready').touch()
    deadline = time.monotonic() + 5
    while len(list(ready.glob('*.ready'))) < 2 and time.monotonic() < deadline:
        time.sleep(.01)
    if len(list(ready.glob('*.ready'))) < 2:
        sys.exit('Both browsers must start before either main suite can finish')
failure = os.environ.get('TEST_BROWSER_FAIL')
sys.exit(1 if failure in (phase, f'{project}:{phase}') else 0)
''')
        self.environment = {**os.environ, 'PATH': str(commands) + os.pathsep + os.environ['PATH'],
                            'TEST_BROWSER_CALLS': str(self.root / 'calls.jsonl'),
                            'TEST_BROWSER_BUILDS': str(self.root / 'builds.txt')}
        for name in ('WEBFILE_E2E_SHARD', 'WEBFILE_E2E_PREFIX', 'WEBFILE_E2E_PORT', 'WEBFILE_E2E_TEST_LIST'):
            self.environment.pop(name, None)

    def run_validation(self, shard='', selectors=(), fail=''):
        return subprocess.run(['bash', str(self.root / 'scripts' / 'validate-browser.sh'),
                               'webkit-ipad', *selectors], cwd=self.root,
                              env={**self.environment, 'WEBFILE_E2E_SHARD': shard,
                                   'TEST_BROWSER_FAIL': fail}, capture_output=True, text=True, timeout=15)

    def calls(self):
        return [json.loads(line) for line in (self.root / 'calls.jsonl').read_text().splitlines()]

    def run_local(self, shards='1', **environment):
        options = [] if shards is None else ['--shards', shards]
        return subprocess.run(['bash', str(self.root / 'scripts' / 'validate-browser.sh'), '--local', *options],
                              cwd=self.root, env={**self.environment, **environment},
                              capture_output=True, text=True, timeout=15)

    def test_local_builds_once_and_runs_both_full_suites_in_parallel(self):
        result = self.run_local(TEST_BROWSER_REQUIRE_OVERLAP='1')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.root / 'builds.txt').read_text().splitlines(), ['frontend', 'server'])
        calls = self.calls()
        self.assertEqual(len(calls), 4)
        configs = []
        states = []
        for project in ('chromium-touch', 'webkit-ipad'):
            main, prefix = [call for call in calls if call['project'] == project]
            self.assertFalse(any(a.startswith('--shard') for a in main['args'] + prefix['args']))
            self.assertEqual(main['prefix'], '')
            self.assertEqual(prefix['prefix'], '/tools/webfile')
            self.assertEqual(main['url'], prefix['url'])
            self.assertEqual(main['worker_state'], prefix['worker_state'])
            states.append(main['worker_state'])
            work = Path(main['report']).parent
            self.assertEqual(work.name, project)
            self.assertEqual(Path(prefix['report']).parent, work)
            self.assertEqual((work / 'test-results' / 'marker.txt').read_text(), 'main')
            self.assertEqual((work / 'test-results-prefix' / 'marker.txt').read_text(), '/tools/webfile')
            configs.append(json.loads((work / 'config.json').read_text()))
        for key in ('listen', 'roots', 'runtime', 'thumbnails'):
            self.assertNotEqual(configs[0][key], configs[1][key])
        self.assertNotEqual(states[0], states[1])

    def test_local_propagates_a_browser_failure_and_waits_for_the_other_suite(self):
        result = self.run_local(TEST_BROWSER_FAIL='webkit-ipad:prefix')
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('webkit-ipad failed', result.stderr)
        self.assertIn('chromium-touch passed', result.stdout)
        self.assertEqual(len(self.calls()), 4)

    def test_local_build_failure_does_not_start_any_browser(self):
        result = self.run_local(TEST_BROWSER_BUILD_FAIL='1')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((self.root / 'builds.txt').read_text().splitlines(), ['frontend'])
        self.assertFalse((self.root / 'calls.jsonl').exists())

    def test_local_defaults_to_two_isolated_shards_per_browser(self):
        result = self.run_local(shards=None, TEST_BROWSER_REQUIRE_OVERLAP='1')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.root / 'builds.txt').read_text().splitlines(), ['frontend', 'server'])
        calls = self.calls()
        main = [call for call in calls if not call['prefix']]
        prefix = [call for call in calls if call['prefix']]
        self.assertEqual(len(main), 4)
        self.assertEqual(len(prefix), 4)
        self.assertEqual(len({call['worker_state'] for call in main}), 4)
        self.assertEqual(len({call['url'] for call in main}), 4)
        for project in ('chromium-touch', 'webkit-ipad'):
            args = [arg for call in main if call['project'] == project for arg in call['args'] if arg.startswith('--shard=')]
            self.assertCountEqual(args, ['--shard=1/2', '--shard=2/2'])
        self.assertFalse(any(arg.startswith('--shard=') for call in prefix for arg in call['args']))

    def test_balanced_list_only_filters_the_main_run(self):
        test_list = self.root / 'shard.list'
        test_list.write_text('base-path.spec.ts\n')
        self.environment['WEBFILE_E2E_TEST_LIST'] = str(test_list)
        result = self.run_validation('2/2')
        self.assertEqual(result.returncode, 0, result.stderr)
        main, prefix = self.calls()
        self.assertIn('--test-list', main['args'])
        self.assertIn(str(test_list), main['args'])
        self.assertNotIn('--shard=2/2', main['args'])
        self.assertNotIn('--test-list', prefix['args'])
        self.assertIn('/shard-2-of-2/', prefix['report'])

    def test_complete_default_suite_and_prefix_keep_separate_diagnostics(self):
        result = self.run_validation()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('Full browser validation: webkit-ipad', result.stdout)
        main, prefix = self.calls()
        self.assertFalse(any(a.startswith('--shard') for a in main['args'] + prefix['args']))
        self.assertEqual(prefix['prefix'], '/tools/webfile')
        work = self.root / 'dist' / 'validation' / 'webkit-ipad'
        self.assertIn('--output=' + str(work / 'test-results'), main['args'])
        self.assertIn('--output=' + str(work / 'test-results-prefix'), prefix['args'])
        self.assertEqual((work / 'test-results' / 'marker.txt').read_text(), 'main')
        self.assertEqual((work / 'test-results-prefix' / 'marker.txt').read_text(), '/tools/webfile')
        self.assertEqual(self.unrelated.read_text(), 'preserve previous diagnostics')

    def test_shards_preserve_coverage_arguments_and_do_not_shard_prefix_check(self):
        result = self.run_validation('2/4', ('tests/e2e/media-updates.spec.ts', '--grep', 'open gallery'))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('Focused browser validation:', result.stdout)
        self.assertIn('Browser shard: 2/4', result.stdout)
        main, prefix = self.calls()
        self.assertIn('--shard=2/4', main['args'])
        self.assertIn('tests/e2e/media-updates.spec.ts', main['args'])
        self.assertIn('open gallery', main['args'])
        self.assertFalse(any(a.startswith('--shard') for a in prefix['args']))
        self.assertIn('/shard-2-of-4/', main['report'])
        self.assertIn('/shard-2-of-4/', prefix['report'])

    def test_different_shards_keep_independent_configuration_and_reports(self):
        for shard in ('2/4', '3/4'):
            result = self.run_validation(shard)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn('Full browser validation:', result.stdout)
        configurations = []
        for index in (2, 3):
            work = self.root / 'dist' / 'validation' / 'webkit-ipad' / f'shard-{index}-of-4'
            self.assertTrue((work / 'results.json').is_file())
            self.assertTrue((work / 'results-prefix.json').is_file())
            configurations.append(json.loads((work / 'config.json').read_text()))
        self.assertNotEqual(configurations[0]['roots'], configurations[1]['roots'])
        self.assertNotEqual(configurations[0]['runtime'], configurations[1]['runtime'])

    def test_invalid_shard_fails_before_build_or_test(self):
        for shard in ('0/4', '5/4', '1/0', '2/04', '../4', '1/4 --grep test', '2', '-1/4'):
            with self.subTest(shard=shard):
                result = self.run_validation(shard)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('WEBFILE_E2E_SHARD must be INDEX/TOTAL', result.stderr)
        self.assertFalse((self.root / 'calls.jsonl').exists())
        self.assertFalse((self.root / 'dist').exists())

    def test_failed_suite_retains_its_diagnostics_and_does_not_run_prefix(self):
        result = self.run_validation('1/4', fail='main')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(self.calls()), 1)
        work = self.root / 'dist' / 'validation' / 'webkit-ipad' / 'shard-1-of-4'
        self.assertEqual((work / 'test-results' / 'marker.txt').read_text(), 'main')
        self.assertTrue(self.unrelated.exists())

    def test_prefix_failure_is_not_hidden_by_successful_shard(self):
        result = self.run_validation('4/4', fail='prefix')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(self.calls()), 2)


class BrowserShardBalanceTests(unittest.TestCase):
    def test_balancing_keeps_all_cases_including_new_cases(self):
        spec = importlib.util.spec_from_file_location('browser_shards', BALANCER)
        balancer = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(balancer)
        project = 'webkit-ipad'
        file = 'other.spec.ts'
        weights = {'slow': 900, 'medium': 600, 'fast': 300}
        titles = [*weights, 'new test']
        inventory = {'suites': [{'title': file, 'specs': [
            {'file': file, 'title': title, 'tests': [{'projectName': project}]} for title in titles
        ]}]}
        lists = balancer.shard_lists(inventory, {(project, (file, title)): duration for title, duration in weights.items()}, 2)
        self.assertEqual(len(lists), 2)
        selected = [line.rsplit(' › ', 1)[1] for value in lists.values() for line in value.splitlines()]
        self.assertCountEqual(selected, titles)
        self.assertNotIn('medium', next(value for value in lists.values() if 'slow' in value))


if __name__ == '__main__':
    unittest.main()
