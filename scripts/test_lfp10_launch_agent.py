import plistlib
import unittest
from uuid import uuid4
from lfp10_launch_agent import render


class LaunchAgentTest(unittest.TestCase):
    def test_login_runs_one_project_once_and_schedules_next_slot(self):
        project = str(uuid4())
        options = dict(python='/opt/test/bin/python3', cloud='/fixture/cloud folder', keys='/fixture/keys',
                       status='/fixture/status', capture='/fixture/capture', restore='/fixture/restore')
        agent = plistlib.loads(plistlib.dumps(render(project, 'live_read_only', **options)))
        self.assertEqual(agent['StartInterval'], 1800)
        self.assertTrue(agent['RunAtLoad'])
        self.assertEqual(agent['ProgramArguments'][2:7], [project, '--scope', 'live_read_only', '--count', '1'])
        self.assertIn('/fixture/cloud folder', agent['ProgramArguments'])
        self.assertNotIn('KeepAlive', agent)
        self.assertRaises(ValueError, render, project, 'desktop_coordination', **options)
        self.assertRaises(ValueError, render, project, 'live_read_only', **dict(options, capture='relative'))
        desktop = render('booking-team', 'desktop_coordination', **options, database='desktop',
                         mysql_bin='/opt/mysql', mysql_defaults='/private/mysql.cnf', mapping='/private/repos.json')
        self.assertEqual(desktop['EnvironmentVariables']['MELDLOOP_DESKTOP_DB'], 'desktop')
        self.assertNotIn('--expire-desktop', desktop['ProgramArguments'])
        configured = render('booking-team', 'desktop_coordination', **options, database='desktop',
                            mysql_bin='/opt/mysql', mysql_defaults='/private/mysql.cnf', mapping='/private/repos.json',
                            expire_desktop=True)
        self.assertIn('--expire-desktop', configured['ProgramArguments'])
        self.assertRaises(ValueError, render, project, 'live_read_only', **options, expire_desktop=True)
        self.assertNotEqual(desktop['Label'], agent['Label'])
