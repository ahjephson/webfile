#!/usr/bin/env python3
"""Bind a tested release package to its source commit and version."""

import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys


def digest(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def is_release_candidate(version):
    match = re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+(-rc\.[1-9][0-9]*)?', version)
    if not match:
        raise ValueError('version must be x.y.z or x.y.z-rc.N with a positive RC number')
    return match.group(1) is not None


def manifest(directory, version, commit):
    is_release_candidate(version)
    if not re.fullmatch(r'[0-9a-f]{40}', commit):
        raise ValueError('commit must be a full Git SHA')
    archive = f'webfile-{version}-linux-amd64.tar.gz'
    checksum = archive + '.sha256'
    archive_digest = digest(directory / archive)
    expected = f'{archive_digest}  {archive}\n'
    if (directory / checksum).read_text() != expected:
        raise ValueError('package checksum does not match the archive')
    return {
        'version': version,
        'commit': commit,
        'files': {archive: archive_digest, checksum: digest(directory / checksum)},
    }


def select_run(payload, commit):
    if not re.fullmatch(r'[0-9a-f]{40}', commit):
        raise ValueError('commit must be a full Git SHA')
    runs = [run for run in payload.get('workflow_runs', []) if
            run.get('head_sha') == commit and run.get('head_branch') == 'main' and
            run.get('event') in ('push', 'workflow_dispatch') and
            run.get('status') == 'completed' and run.get('conclusion') == 'success']
    if not runs:
        raise ValueError('no successful main validation for this exact commit; validate before tagging')
    return max(run['id'] for run in runs)


def stage_draft(directory, manifest, repository):
    version, commit = manifest['version'], manifest['commit']
    prerelease = is_release_candidate(version)
    response = subprocess.run(['gh', 'api', '--paginate', '--slurp',
                               f'repos/{repository}/releases?per_page=100'],
                              check=True, capture_output=True, text=True)
    releases = [release for page in json.loads(response.stdout) for release in page
                if release['tag_name'] == version]
    if not releases:
        prerelease_flags = ['--prerelease', '--latest=false'] if prerelease else []
        subprocess.run(['gh', 'release', 'create', version,
                        *(str(directory / name) for name in manifest['files']),
                        '--repo', repository, '--draft', '--verify-tag', '--target', commit,
                        '--notes-file', f'releases/RELEASE_NOTES_{version}.md',
                        '--title', f'WebFile {version}', *prerelease_flags], check=True)
        return

    if len(releases) != 1:
        raise ValueError(f'multiple GitHub releases match {version}')
    release = releases[0]
    if not release['draft']:
        print(f'WebFile {version} is already published. {release["html_url"]}')
        return
    if release['prerelease'] != prerelease:
        raise ValueError(f'existing draft {version} has the wrong prerelease status')
    # GitHub uses the existing tag as the target when a draft is published.
    if release['target_commitish'] not in (commit, 'main'):
        raise ValueError(f'existing draft {version} targets a different commit')

    assets = {asset['name']: asset for asset in release['assets']}
    missing = []
    starters = []
    for name, sha256 in manifest['files'].items():
        asset = assets.get(name)
        if asset is None:
            missing.append(str(directory / name))
        elif asset['state'] == 'starter' and asset.get('size') == 0 and not asset.get('digest'):
            starters.append(asset['id'])
            missing.append(str(directory / name))
        elif asset['state'] != 'uploaded' or asset.get('digest') != f'sha256:{sha256}':
            raise ValueError(f'existing draft asset {name} does not match the tested package')
    for asset_id in starters:
        subprocess.run(['gh', 'api', '--method', 'DELETE',
                        f'repos/{repository}/releases/assets/{asset_id}'], check=True)
    if missing:
        subprocess.run(['gh', 'release', 'upload', version, *missing, '--repo', repository], check=True)
    print(f'WebFile {version} is staged as a draft. {release["html_url"]}')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('operation', choices=['check-version', 'create', 'verify', 'select-run', 'prepare-draft'])
    parser.add_argument('--directory', type=Path)
    parser.add_argument('--version')
    parser.add_argument('--commit')
    parser.add_argument('--repository')
    args = parser.parse_args()
    if args.operation == 'check-version':
        if args.version is None:
            parser.error('check-version requires --version')
        is_release_candidate(args.version)
        return
    if args.commit is None:
        parser.error(f'{args.operation} requires --commit')
    if args.operation == 'select-run':
        print(select_run(json.load(sys.stdin), args.commit))
        return
    if args.directory is None or args.version is None:
        parser.error(f'{args.operation} requires --directory and --version')
    if args.operation == 'prepare-draft' and not args.repository:
        parser.error('prepare-draft requires --repository')
    expected = manifest(args.directory, args.version, args.commit)
    record = args.directory / 'release-candidate.json'
    if args.operation == 'create':
        record.write_text(json.dumps(expected, indent=2) + '\n')
    elif json.loads(record.read_text()) != expected:
        raise ValueError('tested package provenance does not match this release')
    if args.operation == 'prepare-draft':
        stage_draft(args.directory, expected, args.repository)
    else:
        print(f'{args.operation}: {args.version} from {args.commit}')


if __name__ == '__main__':
    main()
