"""Render a macOS login agent for an operator-approved project backup command."""
import argparse
import os
from pathlib import Path
import plistlib
import sys
from uuid import UUID

from lfp10_backup_status import DESKTOP_SCOPE, backup_id


def render(project, scope, *, python, cloud, keys, status, capture, restore, interval=1800,
           mysql_defaults=None, mysql_bin=None, database=None, mapping=None, expire_desktop=False, personal_desktop=False):
    if not 0 < interval < 3600:
        raise ValueError('Expected an interval below one hour')
    if scope not in ('settled_tasks', 'live_read_only', DESKTOP_SCOPE):
        raise ValueError('Unknown recovery scope')
    identifier = backup_id(project) if scope == DESKTOP_SCOPE else str(UUID(project))
    def absolute(value):
        path = Path(value)
        if not path.is_absolute():
            raise ValueError('Use absolute deployment paths')
        return str(path)
    worker = Path(__file__).with_name('lfp10_onedrive_backup.py').resolve(strict=True)
    label = f'dev.meldloop.backup.{scope}.{identifier}'
    args = [absolute(python), str(worker), project, '--scope', scope, '--count', '1']
    for name, value in [('cloud',cloud), ('keys',keys), ('status',status), ('capture',capture), ('restore',restore)]:
        args.extend(['--'+name, absolute(value)])
    if expire_desktop:
        if scope != DESKTOP_SCOPE:
            raise ValueError('Desktop retention requires the desktop scope')
        args.append('--expire-desktop')
    exe_folder = str(Path(absolute(python)).parent)
    env = {'PATH': os.pathsep.join([exe_folder, '/usr/bin', '/bin', '/usr/sbin', '/sbin'])}
    if scope == DESKTOP_SCOPE:
        if not all((mysql_defaults or personal_desktop, mysql_bin, database, mapping)):
            raise ValueError('Desktop backup needs the MySQL client, defaults file, database and repository map')
        if mysql_defaults:
            env['MELDLOOP_MYSQL_DEFAULTS']=absolute(mysql_defaults)
        env.update(MELDLOOP_MYSQL_BIN=absolute(mysql_bin),
                   MELDLOOP_DESKTOP_DB=database, MELDLOOP_DESKTOP_MAPPING=absolute(mapping))
    return {'Label': label, 'ProgramArguments': args, 'EnvironmentVariables': env,
            'RunAtLoad': True, 'StartInterval': interval, 'ProcessType': 'Background', 'Umask': 0o077}


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument('project')
    cli.add_argument('--scope', default='settled_tasks', choices=['settled_tasks', 'live_read_only', DESKTOP_SCOPE])
    cli.add_argument('--python', default=sys.executable)
    for name in ('cloud', 'keys', 'status', 'capture', 'restore'):
        cli.add_argument('--'+name, required=True)
    for name in ('mysql-defaults', 'mysql-bin', 'database', 'mapping'):
        cli.add_argument('--'+name)
    cli.add_argument('--interval', type=int, default=1800)
    cli.add_argument('--personal-desktop',action='store_true',help='read the live desktop socket or a brief cold APFS clone')
    cli.add_argument('--expire-desktop', action='store_true', help='enable 30-day desktop retention')
    args = cli.parse_args()
    try:
        agent = render(**vars(args))
    except ValueError as err:
        cli.error(str(err))
    plistlib.dump(agent, sys.stdout.buffer)


if __name__ == '__main__':
    main()
