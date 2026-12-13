export const WORKSPACES = {
  overview: { title: '总览', default: 'overview', subviews: ['overview'] },
  accounts: { title: '账号', default: 'pool', subviews: ['pool', 'packages', 'tasks'] },
  observability: { title: '观测', default: 'usage', subviews: ['usage', 'channel', 'models', 'logs'] },
  system: { title: '系统', default: 'keys', subviews: ['keys', 'config', 'security'] },
};

export const VIEW_WORKSPACE = {
  overview: 'overview', accounts: 'accounts', pool: 'accounts', packages: 'accounts',
  taskscenter: 'accounts', tasks: 'accounts', usage: 'observability', channel: 'observability',
  models: 'observability', logs: 'observability', keys: 'system', config: 'system', security: 'system',
};

export const LEGACY_HASH = {
  accounts: 'accounts/pool', usage: 'observability/usage', packages: 'accounts/packages',
  channel: 'observability/channel', taskscenter: 'accounts/tasks', models: 'observability/models',
  keys: 'system/keys', config: 'system/config', logs: 'observability/logs', security: 'system/security',
};

export function canonicalSubview(v) {
  if (v === 'accounts') return 'pool';
  if (v === 'taskscenter') return 'tasks';
  return v || 'overview';
}

export function routeHash(workspace, subview) {
  const def = WORKSPACES[workspace];
  if (!def) return '#overview';
  const sub = def.subviews.includes(subview) ? subview : def.default;
  return workspace === 'overview' ? '#overview' : '#' + workspace + '/' + sub;
}

export function parseRoute(hash) {
  const raw = String(hash == null ? (typeof location !== 'undefined' ? location.hash : '#overview') : hash).replace(/^#/, '');
  const value = LEGACY_HASH[raw] || raw;
  const bits = value.split('/');
  const ws = bits[0];
  const def = WORKSPACES[ws];
  if (!def) return { workspace: 'overview', subview: 'overview' };
  const sub = bits[1] || def.default;
  return { workspace: ws, subview: def.subviews.includes(sub) ? sub : def.default };
}
