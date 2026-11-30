import {once} from 'node:events';
import {createServer} from 'node:http';

// Browser tests only need file URLs and local Gent servers. Chromium sends every other HTTP
// request or HTTPS tunnel here. Reject it locally so a page or redirect cannot call Google.
// This server never resolves the destination or opens an outbound connection.
export async function startLocalBrowserNetwork() {
  const server = createServer((_request, response) => {
    response.writeHead(403, {'Content-Type': 'text/plain'});
    response.end('External HTTP is disabled in Gent browser tests.');
  });
  server.on('connect', (_request, socket) => {
    socket.end('HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n');
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return {
    proxy: {server: `http://127.0.0.1:${server.address().port}`, bypass: '127.0.0.1,[::1]'},
    async close() {
      const closed = once(server, 'close');
      server.close();
      server.closeAllConnections();
      await closed;
    },
  };
}
