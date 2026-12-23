import assert from 'node:assert/strict';

// Both inspectors can open and navigate a saved task with the file service offline. Only
// an explicit selection may call the host. An update also cancels any outstanding selection.
export async function checkAttachmentPreview(page, expect) {
  for (const kind of ['state', 'view']) {
    const expected = await page.evaluate(async kind => {
      const {createRunExplorer} = await import('/explorer/index.js');
      const canvas = document.createElement('canvas');
      canvas.width = 2; canvas.height = 1;
      const png = await new Promise(resolve => canvas.toBlob(resolve, 'image/png'));
      const hash = await crypto.subtle.digest('SHA-256', await png.arrayBuffer());
      const digest = Array.from(new Uint8Array(hash),
        byte => byte.toString(16).padStart(2, '0')).join('');
      const refs = ['image/jpeg', 'image/png', 'image/webp', 'application/pdf'].map((mime, i) =>
        ({id: crypto.randomUUID(), sha256: i === 2 ? '0'.repeat(64) : digest,
          mimeType: mime, sizeBytes: i === 0 ? png.size + 1 : png.size}));
      const history = {revision: 1, entries: [{id: 'task', order: 1, contextId: 'root',
        Origin: 'user_input', Messages: [{Role: 'human', Parts: [{Text: 'Review.'}, ...refs]}]}]};
      const source = kind === 'view' ? {displayVersion: 1, runId: 'preview-run', history} :
        {RunId: 'preview-run', History: history};
      const input = {kind, json: JSON.stringify(source)};
      const host = document.createElement('section');
      host.id = 'file-test'; document.body.prepend(host);
      host.reads = [];
      const explorer = createRunExplorer(host, input, {async fetchAttachment(ref, signal) {
        host.reads.push(ref);
        host.signal = signal;
        if (ref.id === refs[3].id) throw new Error('File is unavailable.');
        return png.slice(0, png.size, 'application/octet-stream');
      }});
      host.reload = () => explorer.update(input);
      host.dispose = () => { explorer.destroy(); host.remove(); };
      return refs;
    }, kind);
    const host = page.locator('#file-test');
    const buttons = host.getByRole('button', {name: 'Open file', exact: true});
    await expect(buttons).toHaveCount(4);
    await host.getByRole('button', {name: 'Messages', exact: true}).click();
    assert.deepEqual(await host.evaluate(node => node.reads), []);
    await buttons.nth(1).click();
    const image = host.getByRole('img', {name: 'Selected attachment'});
    await expect.poll(() => image.evaluate(node => node.naturalWidth)).toBe(2);
    assert.deepEqual(await host.evaluate(node => node.reads), [expected[1]]);
    await host.evaluate(node => node.reload());
    await expect(image).toHaveCount(0);
    assert.equal(await host.evaluate(node => node.signal.aborted), true);
    await buttons.nth(3).click();
    await expect(host.locator('.ge-file-preview')).toHaveText('File is unavailable.');
    assert.deepEqual(await host.evaluate(node => node.reads), [expected[1], expected[3]]);
    await buttons.nth(2).click();
    await expect(host.locator('.ge-file-preview'))
      .toHaveText('The file digest differs from the saved attachment.');
    await buttons.nth(0).click();
    await expect(host.locator('.ge-file-preview'))
      .toHaveText('The file size differs from the saved attachment.');
    await expect(image).toHaveCount(0);
    assert.deepEqual(await host.evaluate(node => node.reads),
      [expected[1], expected[3], expected[2], expected[0]]);
    await host.evaluate(node => node.dispose());
  }
}
