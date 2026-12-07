// Display v1 references a child-first table. Link each physical node once. A history record
// used by three events stays one object, with all three logical paths available to the UI.
export function readDisplay(source) {
  if (!Object.hasOwn(source, 'displayVersion')) return source;
  if (source.displayVersion !== 1) {
    throw new Error(`Unsupported RunView display version ${source.displayVersion}.`);
  }
  const values = Object.hasOwn(source, 'displayValues') ? source.displayValues : [];
  if (!Array.isArray(values)) throw new Error('Invalid RunView display values.');
  delete source.displayValues;

  function link(value, limit, literal = false) {
    if (value === null || typeof value !== 'object') return value;
    if (!Array.isArray(value) && !literal) {
      const keys = Object.keys(value);
      if (keys.length === 1 && keys[0] === '$') {
        const id = value.$;
        if (!Number.isSafeInteger(id) || id < 0 || id >= limit) {
          throw new Error('Invalid RunView display reference.');
        }
        return values[id];
      }
      if (keys.length === 1 && keys[0] === '~') {
        const object = value['~'];
        if (!object || typeof object !== 'object' || Array.isArray(object)) {
          throw new Error('Invalid RunView display literal.');
        }
        return link(object, limit, true);
      }
    }
    for (const key of Object.keys(value)) value[key] = link(value[key], limit);
    return value;
  }
  for (let i = 0; i < values.length; i++) values[i] = link(values[i], i);
  return link(source, values.length);
}
