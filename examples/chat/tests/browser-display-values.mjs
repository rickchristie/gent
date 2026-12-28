import assert from 'node:assert/strict';
import {readRunData} from '../web/explorer/data.js';

// Select the accepted event in the explorer. Inspect the exact value sent to the host by its
// selection callback, including siblings and map entries when a child codec fails after replay.
export async function checkDisplayValues(page, load, expect, openSource) {
  const problem = 'test.provider-problem', phase = 'test.phase';
  const queued = {type: phase, version: 1, data: 'queued'};
  const sent = {...queued, data: 'sent'};
  const phases = {First: queued, Steps: [queued, sent], Bytes: 'AQI='};
  const text = data => ({type: '/string', declaredType: '/string', version: 1, data});
  const marker = (path, type, error) => ({unavailable: true, path, type,
    error: `encode ${type}: ${error}`});

  for (const name of ['typed-nil', 'typed-nil-unavailable', 'nil-pointer', 'success']) {
    const json = await load(name);
    const data = readRunData({kind: 'view', json});
    const audit = data.activity.find(row => row.source.payload.EventName === 'app:audit');
    const call = data.activity.find(row => row.source.type === 'model_call_finished');
    const root = audit.path + '/payload/Data/2';
    const entry = root + '/Checks/0/items/0';
    const missing = name === 'typed-nil-unavailable';
    const failedField = path => marker(path, problem, 'test provider codec unavailable');
    const key = missing ? marker(entry + '/key', phase, 'phase label unavailable. '.repeat(3000)) :
      {type: phase, version: 1, data: 'closed'};
    const value = missing ? failedField(entry + '/value') :
      {type: problem, version: 1, data: {details: 'absent'}};
    const checks = {type: 'map', version: 1, data: {key: phase, element: problem,
      items: [{key, value}]}};
    const fields = {Action: text('check order'), Tracking: text('trace-184'),
      Problem: missing ? failedField(root + '/Problem') :
        {type: problem, declaredType: problem, version: 1, data: 'offline'},
      Checks: {type: 'slice', declaredType: `[]map[${phase}]${problem}`, version: 1, data: {
        element: `map:["${phase}","${problem}"]`, values: [checks]}}};
    const errorPath = call.path + '/payload/Error';
    const errors = {
      'typed-nil': {type: problem, version: 1, data: {details: 'absent'},
        message: 'No diagnostic details supplied.'},
      'typed-nil-unavailable': failedField(errorPath),
      'nil-pointer': {type: 'test.pointer-problem', version: 1, data: {kind: 'empty'}, message: {
        unavailable: true, type: 'test.pointer-problem', path: errorPath + '/message',
        error: 'read error message: error message requires a receiver'}},
      success: null,
    };
    const expectedError = errors[name];
    assert.deepEqual(call.source.payload.Error, expectedError);
    assert.deepEqual(data.messages.map(row => [row.source.Role, row.source.Parts,
      row.source.Continuation]), [
      ['human', [{Text: 'Review this order.'}], null],
      ['ai', null, {Provider: 'fixture', Items: [{id: 'native-1'}]}],
      ['ai', [], {Provider: 'fixture', Items: [{id: 'native-2'}]}],
    ]);

    await page.evaluate(async json => {
      const {createRunExplorer} = await import('./index.js');
      document.querySelector('#values-test')?.remove();
      const host = document.createElement('section');
      host.id = 'values-test';
      document.body.prepend(host);
      createRunExplorer(host, {kind: 'view', json}, {onSelect: item => { host.selected = item; }});
    }, json);
    const region = page.locator('#values-test');
    await region.locator('[data-kind="task-step"]').click();
    await expect(region.locator('.ge-detail .ge-model-message .ge-content'))
      .toHaveText('Review this order.');
    const model = region.locator('[data-kind="model-step"]');
    await expect(model.locator('.ge-badge')).toHaveText(expectedError ? 'Error' : 'Complete');
    await model.click();
    const messages = region.locator('.ge-request-content .ge-model-message');
    await expect(messages.locator('.ge-role')).toHaveText(['1 · Ai', '2 · Ai', '3 · Human']);
    await expect(messages.nth(2).locator('.ge-content')).toHaveText('Review this order.');
    for (const [index, id] of ['native-1', 'native-2'].entries()) {
      const source = messages.nth(index).locator('details.ge-source');
      await source.locator(':scope > summary').click();
      const native = await openSource(source, ['Source', 'Continuation', 'Items', '0']);
      await expect(native.locator(':scope > .ge-disclosure-body > .json-leaf'))
        .toHaveText(`id: "${id}"`);
    }
    const error = region.locator('.ge-detail .ge-error .ge-content');
    if (expectedError) {
      const message = expectedError.message;
      await expect(error).toHaveText(message?.error || message || 'Saved diagnostic data');
    } else {
      await expect(error).toHaveCount(0);
    }
    await region.getByRole('button', {name: 'Activity', exact: true}).click();
    const event = region.locator('[data-kind="event"]').filter({has: page.locator('.ge-position',
      {hasText: new RegExp('^' + audit.order + '$')})});
    await event.click();
    assert.deepEqual(await region.evaluate(host => host.selected.value.payload.Data),
      ['approved', phases, {type: 'test.audit-fields', version: 1, data: fields}]);
  }
}
