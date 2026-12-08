import assert from 'node:assert/strict';
import {readRunData} from '../web/explorer/data.js';

// Exercise the public selection and the DOM. The registry can give a string key an object
// representation, and a quoted decimal must stay distinct from the same digits in a number.
export async function checkDisplayPolicies(page, load, expect, openSource) {
  const typed = (type, data) => ({type, version: 1, data});
  const queue = hex => typed('test.queue-id', {hex});
  const order = {order_id: 'order-184'};
  const queued = [['6f6666696365', 'Central'], ['fe', 'East'], ['ff', 'West']];
  const amount = '12345678901234567890.25';
  for (const name of ['target-codec', 'pointer-codec']) {
    const json = await load(name);
    const {activity} = readRunData({kind: 'view', json});
    const audit = activity.find(row => row.source.payload.EventName === 'app:policy');
    await page.evaluate(async json => {
      const {createRunExplorer} = await import('./index.js');
      document.querySelector('#policy-test')?.remove();
      const host = document.createElement('section');
      host.id = 'policy-test';
      document.body.prepend(host);
      createRunExplorer(host, {kind: 'view', json}, {onSelect: item => { host.selected = item; }});
    }, json);
    const region = page.locator('#policy-test');
    const calls = region.locator('[data-kind="model-step"]');
    await expect(calls).toHaveCount(3);
    for (const index of [1, 2]) {
      await calls.nth(index).click();
      await expect(region.getByText('1 new or changed · 0 repeated', {exact: true})).toBeVisible();
    }
    await region.getByRole('button', {name: 'Activity', exact: true}).click();
    await region.locator('[data-kind="event"]').filter({has: page.locator('.ge-position',
      {hasText: new RegExp('^' + audit.order + '$')})}).click();
    const data = await region.evaluate(host => host.selected.value.payload.Data);
    assert.deepEqual(data, {
      Queues: typed('map', {element: '/string', key: 'test.queue-id',
        items: queued.map(([hex, label]) => ({key: queue(hex), value: typed('/string', label)}))}),
      Ordinary: {office: 'Central'},
      Inherit: {teams: null, flags: null, id: queue('')},
      Clear: {teams: [], flags: {}, id: queue('')},
      Set: {teams: ['ops'], flags: {notify: true}, id: queue('58')},
      ByValue: typed('test.order', order),
      ByPointer: typed(name === 'target-codec' ? 'test.order' : 'test.order-pointer', order),
      Amount: amount, Quoted: amount,
    });
    const payload = region.locator('.ge-detail > .json-tree > .ge-json-node');
    const fields = await openSource(payload, ['Data']);
    await expect(fields.locator(':scope > .ge-disclosure-body > .json-leaf')).toHaveText([
      `Amount: ${amount}`, `Quoted: "${amount}"`,
    ]);
  }
}
