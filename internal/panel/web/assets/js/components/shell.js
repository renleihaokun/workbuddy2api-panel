import { WORKSPACES } from '../core/router.js';

const NUMBERS = Object.freeze({ overview: '01', accounts: '02', observability: '03', system: '04' });
const ENGLISH = Object.freeze({ overview: 'OVERVIEW', accounts: 'ACCOUNTS', observability: 'OBSERVABILITY', system: 'SYSTEM' });

export function workspaceMeta(workspace) {
  return WORKSPACES[workspace] || WORKSPACES.overview;
}

export function workspaceNumber(workspace) {
  return NUMBERS[workspace] || NUMBERS.overview;
}

export function workspaceEyebrow(workspace) {
  if (workspace === 'overview') return '';
  const meta = workspaceMeta(workspace);
  return meta.title + ' /';
}
