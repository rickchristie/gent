import assert from 'node:assert/strict';
import {once} from 'node:events';
import {readFile, writeFile} from 'node:fs/promises';
import {createServer} from 'node:http';
import {join} from 'node:path';

// Google suspended Gent's project. The test server creates its own dummy Gemini key and accepts
// only this mock's address. Never read a Gemini key or select an endpoint from personal settings.
export async function startGeminiFixture() {
  const answers = ['  **Customer found.** John Smith is customer C001.  ',
    'Your saved code is **Cedar-742**.'];
  const requests = [];
  const server = createServer(async (request, response) => {
    const chunks = [];
    for await (const chunk of request) chunks.push(chunk);
    requests.push(JSON.parse(Buffer.concat(chunks)));
    const index = requests.length;
    const args = index === 1 ? {customer_id: 'missing-customer', email: 'john.smith@email.com'} :
      {email: 'john.smith@email.com'};
    const parts = index <= 2 ? [{functionCall: {name: 'get_customer_info', args}}] :
      [{text: answers[index - 3]}];
    response.writeHead(200, {'Content-Type': 'text/event-stream'});
    response.write(`data: ${JSON.stringify({candidates: [{index: 0,
      content: {role: 'model', parts}}]})}\n\n`);
    setTimeout(() => response.end(`data: ${JSON.stringify({candidates: [{index: 0,
      content: {role: 'model', parts: []}, finishReason: 'STOP'}]})}\n\n`), 1000);
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return {
    environment: {
      CHAT_TEST_GEMINI_FIXTURE_URL: `http://127.0.0.1:${server.address().port}`,
      GENT_LIVE_REPORT_DIR: '',
    },
    async verify(folder) {
      assert.equal(requests.length, 4);
      const purpose = 'This is an automated integration test for Gent, an open-source Go library ' +
        'for building AI agents (https://github.com/rickchristie/gent).';
      for (const request of requests) {
        assert.equal(request.systemInstruction.parts[0].text.split('\n\n')[0], purpose);
      }
      const saved = JSON.parse(await readFile(join(folder, 'gemini-second-state.json'), 'utf8'));
      const outcomes = saved.events.flatMap(event => event.items || []).filter(item =>
        item.kind === 'tool' && item.status !== 'running');
      assert.deepEqual(outcomes.map(item => item.status), ['attention', 'complete']);
      assert.equal(new Set(outcomes.map(item => item.id)).size, 2);
      assert.equal(saved.lastAnswer, answers[1]);
      const prompts = saved.events.flatMap(event => event.items || [])
        .filter(item => item.kind === 'user').map(item => item.text);
      assert.deepEqual(requests[3].contents.filter(message => message.role === 'user')
        .flatMap(message => message.parts.filter(part => Object.hasOwn(part, 'text')))
        .map(part => part.text), prompts);
    },
    async close(folder) {
      server.closeAllConnections();
      await new Promise(resolve => server.close(resolve));
      await writeFile(join(folder, 'native-requests.json'), JSON.stringify(requests, null, 2));
    },
  };
}
