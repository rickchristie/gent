import assert from 'node:assert/strict';
import {once} from 'node:events';
import {request} from 'node:http';
import test from 'node:test';
import {startLocalBrowserNetwork} from '../../scripts/test-browser-network.mjs';

// Exercise both proxy protocols against the local listener. The target uses a reserved name.
test('the browser proxy rejects external HTTP and HTTPS tunnels', async () => {
  const network = await startLocalBrowserNetwork();
  try {
    const proxy = new URL(network.proxy.server);
    const get = request(proxy, {method: 'GET', path: 'http://gent-browser-test.invalid/'});
    const reply = once(get, 'response');
    get.end();
    const [response] = await reply;
    const parts = [];
    for await (const part of response) parts.push(part);
    assert.deepEqual([response.statusCode, Buffer.concat(parts).toString()],
      [403, 'External HTTP is disabled in Gent browser tests.']);

    const connect = request(proxy, {method: 'CONNECT', path: 'gent-browser-test.invalid:443'});
    const tunnel = once(connect, 'connect');
    connect.end();
    const [denied, socket, head] = await tunnel;
    socket.destroy();
    assert.deepEqual([denied.statusCode, head.length], [403, 0]);
  } finally {
    await network.close();
  }
});
