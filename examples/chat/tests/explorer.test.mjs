import test from 'node:test';
import assert from 'node:assert/strict';
import {counterRows, filterRows, parseInspectionJSON, readRunData} from '../web/explorer/data.js';
import {isNumberField} from '../web/explorer/numbers.js';
import {compareRequestMessages} from '../web/explorer/request-diff.js';
import {partText} from '../web/explorer/content.js';

for (const scenario of [
  {name: 'normal values', input: '{"n":7,"text":"123","flag":true,"none":null}',
    expected: {n: 7, text: '123', flag: true, none: null}},
  {name: 'maximum unsigned application value',
    input: '{"n":18446744073709551615,"safe":9007199254740991}',
    expected: {n: '18446744073709551615', safe: 9007199254740991}},
  {name: 'negative integer and escaped text',
    input: String.raw`{"n":-9007199254740992,"text":"Say \"18446744073709551615\"."}`,
    expected: {n: '-9007199254740992', text: 'Say "18446744073709551615".'}},
]) {
  test(`inspect numbers: ${scenario.name}`, () => {
    assert.deepEqual(parseInspectionJSON(scenario.input), scenario.expected);
  });
}

for (const scenario of [
  {name: 'equivalent ordinary decimal and exponent', input: '[1.2500,125e-2,0e45,12e1]',
    expected: [1.25, 1.25, 0, 120], numbers: []},
  {name: 'rounded fraction and exponent ID',
    input: '[12345678901234567890.25,9.007199254740993e15,1.00000000000000001]',
    expected: ['12345678901234567890.25', '9.007199254740993e15', '1.00000000000000001'],
    numbers: [0, 1, 2]},
  {name: 'overflow, underflow, and signed zero', input: '[1e999999,-1e-999999,-0.0]',
    expected: ['1e999999', '-1e-999999', '-0.0'], numbers: [0, 1, 2]},
  {name: 'quoted digits and literal leading NULs',
    input: String.raw`["1.00000000000000001","\u00001e999","\u0000\u0000","\\u0000",1e999]`,
    expected: ['1.00000000000000001', '\u00001e999', '\0\0', '\\u0000', '1e999'], numbers: [4]},
]) {
  test(`inspect exact numbers: ${scenario.name}`, () => {
    const data = parseInspectionJSON(scenario.input);
    assert.deepEqual(data, scenario.expected);
    assert.deepEqual(data.map((_, i) => i).filter(i => isNumberField(data, i)), scenario.numbers);
  });
}

test('number protection preserves field names and JSON syntax', () => {
  const data = parseInspectionJSON(String.raw`{"\u0000":1e999,"q":"\u0000text"}`);
  assert.deepEqual(data, {'\0': '1e999', q: '\0text'});
  assert.equal(isNumberField(data, '\0'), true);
  for (const invalid of ['{9007199254740993:0}', '[0009007199254740993]']) {
    assert.throws(() => parseInspectionJSON(invalid), SyntaxError);
  }
});

test('shared number references keep their type through request comparison', () => {
  const json = `{"displayVersion":1,"runId":"run","history":{"revision":1},
    "displayValues":[1.00000000000000001,{"$":0},"1.00000000000000001"],
    "numbers":[{"value":{"$":1}},{"value":{"$":0}},{"value":{"$":2}}]}`;
  const {numbers} = readRunData({kind: 'view', json}).source;
  assert.deepEqual(numbers, Array.from({length: 3}, () => ({value: '1.00000000000000001'})));
  assert.deepEqual(numbers.map(item => isNumberField(item, 'value')), [true, true, false]);
  const repeated = {repeated: [true], repeatedCount: 1, shownCount: 0};
  const changed = {repeated: [false], repeatedCount: 0, shownCount: 1};
  assert.deepEqual(compareRequestMessages([numbers[0]], [numbers[1]]), repeated);
  assert.deepEqual(compareRequestMessages([numbers[0]], [numbers[2]]), changed);
  assert.deepEqual(compareRequestMessages([numbers[2]], [numbers[0]]), changed);
});

test('message data previews retain JSON number and string types at every depth', () => {
  const input = parseInspectionJSON('[{"Data":{"rate":[1e999,"1e999"]}},{"Data":1e999}]');
  assert.equal(partText(input), `{
  "rate": [
    1e999,
    "1e999"
  ]
}

1e999`);
});

const history = {
  revision: 2,
  entries: [
    {id: 'first', order: 1, contextId: 'root', Origin: 'user_input',
      Messages: [{Role: 'human', Parts: [{Text: 'Original request'}]}]},
    {id: 'correction', order: 2, contextId: 'root', Origin: 'output_correction',
      Messages: [{Role: 'human', Parts: [{Text: 'Use valid JSON'}]}]},
    {id: 'later', order: 3, contextId: 'root', Origin: 'user_input',
      Messages: [{Role: 'human', Parts: [{Text: 'Later request'}]}]},
  ],
  changes: [
    {previousRevision: 0, revision: 1, selections: [{contextId: 'root', active: ['first']}]},
    {previousRevision: 1, revision: 2,
      selections: [{contextId: 'root', active: ['later', 'correction']}], reason: 'compaction'},
  ],
};
const checkpoint = {contexts: [{contextId: 'root', turnOpen: true,
  instructions: [{Role: 'system', Parts: [{Text: 'Use tools'}]}]}]};
for (const kind of ['view', 'state']) {
  test(`${kind}: saved origin, selection order, and source paths`, () => {
    const input = kind === 'view' ? {displayVersion: 1, runId: 'run',
      lastAppliedEventSequenceNumber: 8,
      history, checkpoint} : {RunId: 'run', EventSequenceNumber: 8, History: history,
      Checkpoint: checkpoint};
    const json = JSON.stringify(input);
    const result = readRunData({kind, json});
    const base = kind === 'state' ? '/History' : '/history';
    assert.deepEqual({head: result.head, all: result.messages.map(row => row.text),
      selected: result.selectedMessages.map(row => row.text),
      roles: result.messages.map(row => row.title),
      active: result.messages.map(row => row.active),
      path: result.messages[1].path, matches: filterRows(result.messages, 'LATER REQUEST')
        .map(row => row.entry.id)},
    {head: 8, all: ['Use tools', 'Original request', 'Use valid JSON', 'Later request'],
      selected: ['Use tools', 'Later request', 'Use valid JSON'],
      roles: ['Instructions', 'User', 'Guidance', 'User'],
      active: [true, false, true, true], path: `${base}/entries/0/Messages/0`, matches: ['later']});
    assert.equal(JSON.stringify(input), json);
  });
}

test('counter differences keep full integer precision', () => {
  const input = {contexts: [{contextId: 'root', counters: {
    calls: '18446744073709551615', iterations: 8,
  }, turnCounterBaselines: {calls: '18446744073709551612', iterations: 6}}]};
  assert.deepEqual(counterRows(input), [
    {contextId: 'root', name: 'calls', run: '18446744073709551615', turn: '3'},
    {contextId: 'root', name: 'iterations', run: '8', turn: '2'},
  ]);
});

for (const scenario of [
  {name: 'unknown kind', input: {kind: 'event', json: '{}'},
    expected: 'Select RunState or RunView.'},
  {name: 'null document', input: {kind: 'state', json: 'null'},
    expected: 'Pass RunView display JSON or recovered RunState JSON.'},
  {name: 'raw codec bytes are not diagnostic JSON',
    input: {kind: 'state', json: '{"schemaVersion":8,"digest":"x","state":{}}'},
    expected: 'Pass RunView display JSON or recovered RunState JSON.'},
]) {
  test(scenario.name, () => {
    let error;
    try { readRunData(scenario.input); } catch (failure) { error = failure.message; }
    assert.equal(error, scenario.expected);
  });
}

test('display v1 links repeated items and preserves literal reference-shaped objects', () => {
  const json = JSON.stringify({displayVersion: 1, displayValues: [
    'original', {Text: {$: 0}}, {Role: 'human', Parts: [{$: 1}]},
  ], runId: 'run', history: {revision: 1, entries: [
    {Messages: [{$: 2}, {$: 2}], Metadata: {field: {'~': {'$': 0}}, other: {'~': {'~': 'text'}}}},
  ]}});
  const {entries} = readRunData({kind: 'view', json});
  const message = {Role: 'human', Parts: [{Text: 'original'}]};
  assert.deepEqual(entries, [{Messages: [message, message],
    Metadata: {field: {$: 0}, other: {'~': 'text'}}}]);
  assert.equal(entries[0].Messages[0], entries[0].Messages[1]);
});

for (const [name, data, message] of [
  ['missing version', {displayVersion: undefined}, 'Missing RunView display version.'],
  ['unknown version', {displayVersion: 2}, 'Unsupported RunView display version 2.'],
  ['missing definition', {history: {$: 1}}, 'Invalid RunView display reference.'],
  ['self reference', {displayValues: [{$: 0}]}, 'Invalid RunView display reference.'],
  ['invalid escape', {history: {'~': 0}}, 'Invalid RunView display literal.'],
]) {
  test(name, () => {
    const json = JSON.stringify({displayVersion: 1, ...data});
    assert.throws(() => readRunData({kind: 'view', json}), {message});
  });
}
