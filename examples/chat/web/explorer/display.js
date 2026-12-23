import {copyNumberField} from './numbers.js';

// Display v1 references a child-first table. Link each physical node once. A history record
// used by three events stays one object, with all three logical paths available to the UI.
export function readDisplay(source) {
  if (!Object.hasOwn(source, 'displayVersion')) throw new Error('Missing RunView display version.');
  if (source.displayVersion !== 1) {
    throw new Error(`Unsupported RunView display version ${source.displayVersion}.`);
  }
  const values = Object.hasOwn(source, 'displayValues') ? source.displayValues : [];
  if (!Array.isArray(values)) throw new Error('Invalid RunView display values.');
  delete source.displayValues;

  function link(parent, key, limit, literal = false) {
    const value = parent[key];
    if (value === null || typeof value !== 'object') return;
    if (!Array.isArray(value) && !literal) {
      const keys = Object.keys(value);
      if (keys.length === 1 && keys[0] === '$') {
        const id = value.$;
        if (!Number.isSafeInteger(id) || id < 0 || id >= limit) {
          throw new Error('Invalid RunView display reference.');
        }
        parent[key] = values[id];
        copyNumberField(values, id, parent, key);
        return;
      }
      if (keys.length === 1 && keys[0] === '~') {
        const object = value['~'];
        if (!object || typeof object !== 'object' || Array.isArray(object)) {
          throw new Error('Invalid RunView display literal.');
        }
        parent[key] = object;
        return link(parent, key, limit, true);
      }
    }
    for (const child of Object.keys(value)) link(value, child, limit);
  }
  for (let i = 0; i < values.length; i++) link(values, i, i);
  for (const key of Object.keys(source)) link(source, key, values.length);
  return source;
}
