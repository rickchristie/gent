import assert from 'node:assert/strict';
import {execFileSync} from 'node:child_process';
import {readFile} from 'node:fs/promises';
import {join} from 'node:path';
import {fileURLToPath} from 'node:url';
import {readRunData, parseInspectionJSON} from '../web/explorer/data.js';
import {checkDisplayValues} from './browser-display-values.mjs';
import {checkDisplayPolicies} from './browser-display-policies.mjs';

// Open the exact v4 replay that Go checked. Compare the complete logical view before testing
// navigation, so a missing field outside the rendered panel cannot pass unnoticed.
export async function checkDisplay(browser, url, folder, expect) {
  execFileSync('go', ['test', '.', '-run', '^TestRunViewDisplay.*FromSavedBatches$',
    '-count=1', '-timeout', '300s'], {cwd: fileURLToPath(new URL('../', import.meta.url)),
    env: {...process.env, GENT_DISPLAY_TEST_DIR: folder}});
  const load = name => readFile(join(folder, name + '.json'), 'utf8');
  for (const name of ['long', 'hook']) {
    const {source} = readRunData({kind: 'view', json: await load(name)});
    delete source.displayVersion;
    assert.deepEqual(source, parseInspectionJSON(await load(name + '-logical')));
  }
  const json = await load('provider');
  const {source, activity} = readRunData({kind: 'view', json});
  const call = activity.find(event => event.source.payload?.Error);
  assert.deepEqual(call.source.payload.Error, {
    type: 'test.provider-problem', version: 1, data: 'access denied', message: 'access denied',
  });
  const audit = source.activity.find(event => event.payload?.EventName === 'app:audit');
  const savedReason = data => ({Reason: {type: '/string', declaredType: '/string', version: 1,
    data}});
  assert.deepEqual(audit.payload.Data, [
    {type: 'test.audit', version: 1, data: savedReason('audit reason')},
    {type: 'test.summary', version: 1, data: savedReason('summary reason')},
  ]);
  const failed = readRunData({kind: 'view', json: await load('unavailable')}).source;
  const index = source.activity.indexOf(call.source);
  assert.deepEqual(failed.activity[index].payload.Error, {unavailable: true,
    path: `/activity/${index}/payload/Error`, type: 'test.provider-problem',
    error: 'encode test.provider-problem: test provider codec unavailable'});
  // Only this one field changed when the custom codec failed.
  failed.activity[index].payload.Error = call.source.payload.Error;
  assert.deepEqual(failed, source);

  const page = await browser.newPage();
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await page.goto(url + '/explorer/demo.html');
    await page.evaluate(async json => {
      const {createRunExplorer} = await import('./index.js');
      const host = document.createElement('section');
      host.id = 'display-test';
      document.body.prepend(host);
      host.reads = [];
      createRunExplorer(host, {kind: 'view', json}, {fetchAttachment: async ref => {
        host.reads.push(ref);
        return new Blob(['second PDF'], {type: ref.mimeType});
      }});
    }, json);
    const region = page.locator('#display-test');
    await region.locator('.ge-row[data-kind="model-step"]').click();
    const detail = region.locator('.ge-detail');
    await expect(detail.locator('.ge-error .ge-content')).toHaveText('access denied');
    const schema = detail.locator('details.ge-source').filter({
      has: page.locator('summary').getByText('Full request and call options', {exact: true})});
    await schema.locator(':scope > summary').click();
    const field = await openSource(schema,
      ['Source', 'Options', 'Tools', '0', 'function', 'parameters', 'properties', 'policy_id']);
    await expect(field.locator(':scope > .ge-disclosure-body > .json-leaf'))
      .toHaveText('type: "string"');
    await region.getByRole('button', {name: 'History', exact: true}).click();
    await region.locator('.ge-row').first().click();
    const record = detail.locator('details.ge-source').first();
    await record.locator(':scope > summary').click();
    const parts = await openSource(record,
      ['Source', 'appendedEntries', '0', 'Messages', '0', 'Parts', '0']);
    await expect(parts.locator(':scope > .ge-disclosure-body > .json-leaf'))
      .toHaveText('Text: "Check the policy for this account."');
    assert.deepEqual(await region.evaluate(host => host.reads), []);
    const refs = source.history.entries[0].Messages[0].Parts.slice(1);
    const buttons = region.getByRole('button', {name: 'Open file'});
    await expect(buttons).toHaveCount(2);
    await buttons.nth(1).click();
    await expect(region.getByRole('link', {name: 'Download file'})).toBeVisible();
    assert.deepEqual(await region.evaluate(host => host.reads), [refs[1]]);
    await checkDisplayValues(page, load, expect, openSource);
    await checkDisplayPolicies(page, load, expect, openSource);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function openSource(node, names) {
  for (const name of names) {
    node = node.locator(':scope > .ge-disclosure-body > .ge-json-node, ' +
      ':scope > .ge-disclosure-body > .json-tree > .ge-json-node').filter({
      has: node.page().locator(':scope > summary > span').filter({
        hasText: new RegExp('^' + name + ' · ')})});
    if (!(await node.evaluate(el => el.open))) await node.locator(':scope > summary').click();
  }
  return node;
}
