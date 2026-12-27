import {expect, it, vi} from 'vitest';
import {render, screen} from '@testing-library/react';
import PMBackupStatus from '../src/PMBackupStatus';

it.each([
  ['live_read_only', '运行中任务的代码、执行记录、项目数据库与预算账本（只读恢复）'],
  ['settled_tasks', '已结束任务的代码、执行记录、项目数据库与预算账本'],
])('shows the last verified %s scope after the next backup fails', async (scope, label) => {
  const time = '2026-11-25T05:30:01Z';
  const api = vi.fn().mockResolvedValue({phase:'failed', freshness:'current', last_verified:{scope, captured_at:time, verified_at:time}});
  render(<PMBackupStatus api={api} project="project-a"/>);
  expect(await screen.findByText(label)).toBeVisible();
  expect(screen.getByRole('alert')).toHaveTextContent('最近一次备份失败');
  expect(api).toHaveBeenCalledWith('/projects/project-a/backup-status');
});
