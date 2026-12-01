// Keep the fixture entry point usable from the release gate and on its own.
import {mkdtemp} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import {join} from 'node:path';

process.env.CHAT_TEST_PROVIDER = 'gemini';
process.env.CHAT_TEST_OUTPUT_DIR ||= await mkdtemp(join(tmpdir(), 'gent-google-fixture-'));
await import('./browser.mjs');
