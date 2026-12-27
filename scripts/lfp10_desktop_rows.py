"""Read the desktop coordination projection from one consistent MySQL transaction."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys

from lfp10_backup_status import backup_id

# Every SELECT has an explicit ownership predicate. Private conversations are
# represented only by their original ID when a selected issue references them.
QUERIES = {
    'projects': ("id,name,owner_user_id,payload->>'$.defaultRepositoryId'", "projects WHERE BINARY id=@p AND payload->>'$.archivedAt' IS NULL", 'id'),
    'members': ('project_id,user_id,role', 'project_members WHERE BINARY project_id=@p', 'user_id'),
    'users': ('id,login_name,chinese_name', 'users WHERE id IN (SELECT owner_user_id FROM projects WHERE BINARY id=@p UNION SELECT user_id FROM project_members WHERE BINARY project_id=@p)', 'id'),
    'repos': ("id,project_id,name,payload->>'$.localPath'", 'repositories WHERE BINARY project_id=@p', 'id'),
    'issues': ("id,project_id,number,title,status,assignee_user_id,payload->>'$.description',payload->>'$.repositoryId',payload->'$.repositoryIds',payload->>'$.conversationSessionId'", 'issues WHERE BINARY project_id=@p', 'id'),
    'comments': ("c.id,c.issue_id,c.payload->>'$.body',c.payload->>'$.authorType',c.payload->>'$.authorId'", 'issue_comments c JOIN issues i ON BINARY i.id=BINARY c.issue_id WHERE BINARY i.project_id=@p', 'c.id'),
    'threads': ('s.id,s.project_id', "assistant_sessions s WHERE BINARY s.project_id=@p AND EXISTS (SELECT 1 FROM issues i WHERE BINARY i.project_id=@p AND BINARY i.payload->>'$.conversationSessionId'=BINARY s.id)", 's.id'),
    'checks': ("id,project_id,reviewer,left_issue,right_issue,state,sources,result,decision,source_digest,DATE_FORMAT(updated_at,'%Y-%m-%dT%H:%i:%s.%fZ')", 'workbench_coordination_watches WHERE BINARY project_id=@p', 'id'),
}
TABLES = ('projects', 'project_members', 'users', 'repositories', 'issues', 'issue_comments', 'assistant_sessions', 'workbench_coordination_watches')
MAX_BYTES = 64 * 1024 * 1024


def read_rows(project):
    backup_id(project)
    config = Path(os.environ['MELDLOOP_MYSQL_DEFAULTS']).resolve(strict=True)
    schema = os.environ['MELDLOOP_DESKTOP_DB']
    if config.stat().st_mode & 0o077 or not re.fullmatch(r'[a-zA-Z0-9_]+', schema):
        raise ValueError('Expected private MySQL configuration and a database name')
    tables = ','.join("'" + t + "'" for t in TABLES)
    statements = ['SET SESSION TRANSACTION ISOLATION LEVEL REPEATABLE READ',
                  "SET time_zone='+00:00'", 'START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY',
                  f"SET @p=UNHEX('{project.encode().hex()}')",
                  f"SELECT JSON_ARRAY('engines',COUNT(*)) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name IN ({tables}) AND engine='InnoDB'"]
    for kind, (columns, relation, order) in QUERIES.items():
        statements.append(f"SELECT JSON_ARRAY('{kind}',{columns}) FROM {relation} ORDER BY {order}")
    cmd = [os.environ.get('MELDLOOP_MYSQL_BIN', 'mysql'), f'--defaults-file={config}', '--skip-force', '--batch', '--raw', '--skip-column-names', '--default-character-set=utf8mb4', '--database='+schema]
    from tempfile import TemporaryFile
    with TemporaryFile() as out:
        subprocess.run(cmd, input=';\n'.join(statements + ['COMMIT;']), text=True, stdout=out, check=True, timeout=110)
        if out.tell() > MAX_BYTES:
            raise ValueError('Desktop projection exceeds size limit')
        out.seek(0)
        if json.loads(out.readline()) != ['engines', len(TABLES)]:
            raise ValueError('Expected transactional desktop tables')
        result = {name: [] for name in QUERIES}
        for line in out:
            kind, *row = json.loads(line)
            result[kind].append(row)
    return result


def validate(project, rows):
    if set(rows) != set(QUERIES) or len(rows['projects']) != 1 or rows['projects'][0][0] != project:
        raise ValueError('Desktop project missing or mismatched')
    def index(table, key=0):
        items = {r[key]: r for r in rows[table]}
        if len(items) != len(rows[table]):
            raise ValueError('Duplicate object in ' + table)
        return items
    for table in ('issues', 'repos', 'threads', 'checks'):
        if any(r[1] != project for r in rows[table]):
            raise ValueError('Foreign desktop row')
    users, members = index('users'), index('members', 1)
    owner, default_repo = rows['projects'][0][2:]
    if set(users) != set(members) | ({owner} if owner is not None else set()):
        raise ValueError('Incomplete membership')
    if any(p != project or role not in ('member', 'maintainer', 'viewer') for p, _, role in members.values()):
        raise ValueError('Unknown membership')
    issues, repos, threads = index('issues'), index('repos'), index('threads')
    if default_repo and default_repo not in repos:
        raise ValueError('Missing default repository')
    for issue in issues.values():
        repo, other, thread = issue[7:]
        if (repo and repo not in repos) or any(r not in repos for r in other or []) or (thread and thread not in threads):
            raise ValueError('Unresolved issue reference')
    if any(r[1] not in issues for r in index('comments').values()):
        raise ValueError('Unresolved comment')
    for _, _, _, left, right, state, sources, result, decision, digest, _ in index('checks').values():
        if left == right or left not in issues or right not in issues:
            raise ValueError('Invalid check sources')
        if sources:
            if [s['issue'] for s in sources] != [left, right]:
                raise ValueError('Foreign evidence')
            import hashlib
            refs = [s['ref'] for s in sources]
            if hashlib.sha256(''.join(refs).encode()).hexdigest() != digest:
                raise ValueError('Source digest mismatch')
            if result and sorted(result['refs']) != sorted(refs):
                raise ValueError('Result evidence mismatch')
        if state in ('assigned', 'closed'):
            tasks = (decision or {}).get('tasks', [])
            if (not sources or len(tasks) != 2 or len({left, right, *(t['issueId'] for t in tasks)}) != 4
                    or any(t['issueId'] not in issues or not t.get('owner') for t in tasks) or not decision.get('by')):
                raise ValueError('Incomplete confirmed assignment')


if __name__ == '__main__':
    data = read_rows(sys.argv[1])
    validate(sys.argv[1], data)
    print(json.dumps(data, ensure_ascii=False))
