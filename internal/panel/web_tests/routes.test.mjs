import test from 'node:test';
import assert from 'node:assert/strict';
import { parseRoute, routeHash, canonicalSubview } from '../web/assets/js/core/router.js';
import { esc, shortErr } from '../web/assets/js/core/dom.js';
import { fmtTok, fmtCredit, ago } from '../web/assets/js/core/format.js';
import { ACCOUNTS_PAGE } from '../web/assets/js/pages/accounts.js';
import { OBSERVABILITY_PAGE } from '../web/assets/js/pages/observability.js';
import { SYSTEM_PAGE } from '../web/assets/js/pages/system.js';

test('canonical routes and legacy aliases resolve to four workspaces', () => {
  const cases = [
    ['#overview', 'overview/overview'],
    ['#accounts', 'accounts/pool'],
    ['#packages', 'accounts/packages'],
    ['#channel', 'observability/channel'],
    ['#taskscenter', 'accounts/tasks'],
    ['#models', 'observability/models'],
    ['#keys', 'system/keys'],
    ['#config', 'system/config'],
    ['#logs', 'observability/logs'],
    ['#unknown', 'overview/overview'],
  ];
  for (const [hash, expected] of cases) {
    const got = parseRoute(hash);
    assert.equal(got.workspace + '/' + got.subview, expected, hash);
  }
  assert.equal(canonicalSubview('accounts'), 'pool');
  assert.equal(routeHash('overview', 'overview'), '#overview');
  assert.equal(routeHash('accounts', 'pool'), '#accounts/pool');
  assert.equal(routeHash('observability', 'logs'), '#observability/logs');
});

test('dynamic text is escaped for markup and attributes', () => {
  assert.equal(esc('<a title="x&y">\'</a>'), '&lt;a title=&quot;x&amp;y&quot;&gt;&#39;&lt;/a&gt;');
  assert.equal(shortErr('<html><title>401</title> body'), '401 body');
});

test('ledger formatters keep missing values distinct from zero', () => {
  assert.equal(fmtTok(null), '—');
  assert.equal(fmtTok(0), '0');
  assert.equal(fmtTok(1_500_000), '1.50M');
  assert.equal(fmtCredit(1234.5), '1,234.5');
  assert.equal(ago('0001-01-01T00:00:00Z'), '—');
});

test('page metadata covers every workspace subview', () => {
  assert.deepEqual(Object.keys(ACCOUNTS_PAGE.subviews), ['pool', 'packages', 'tasks']);
  assert.deepEqual(Object.keys(OBSERVABILITY_PAGE.subviews), ['usage', 'channel', 'models', 'logs']);
  assert.deepEqual(Object.keys(SYSTEM_PAGE.subviews), ['keys', 'config', 'security']);
});
