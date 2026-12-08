// Preserve the source spelling of numbers that would change on display. The public data keeps
// exact digits as strings. Remember their JSON type on the owning field for source and diff.
const numberFields = new WeakMap();
const jsonNumber = /^(-?)(0|[1-9]\d*)(?:\.(\d+))?(?:[eE]([+-]?\d+))?$/;

function markNumber(parent, key) {
  if (!numberFields.has(parent)) numberFields.set(parent, new Set());
  numberFields.get(parent).add(String(key));
}

export function isNumberField(parent, key) {
  return numberFields.get(parent)?.has(String(key)) === true;
}

export function copyNumberField(source, from, target, to) {
  if (isNumberField(source, from)) markNumber(target, to);
}

// A message preview includes JSON data as text. Use the original number tokens at any depth,
// including when the part itself contains only one number.
export function inspectionFieldText(parent, key, indent = '') {
  const value = parent[key];
  if (isNumberField(parent, key)) return value;
  if (value === null || typeof value !== 'object') return JSON.stringify(value);
  const keys = Object.keys(value);
  const array = Array.isArray(value);
  if (!keys.length) return array ? '[]' : '{}';
  const childIndent = indent + '  ';
  const fields = keys.map(name => childIndent + (array ? '' : JSON.stringify(name) + ': ') +
    inspectionFieldText(value, name, childIndent));
  return (array ? '[' : '{') + '\n' + fields.join(',\n') + '\n' + indent + (array ? ']' : '}');
}

// Compare decimal values without expanding a large exponent. For example, 1.250e0 and 1.25
// have the same coefficient and scale, but 1.25000000000000001 has a different coefficient.
function decimalKey(token) {
  const [, sign, whole, fraction = '', power = '0'] = jsonNumber.exec(token);
  const digits = (whole + fraction).replace(/^0+/, '');
  if (!digits) return sign + '0';
  let end = digits.length;
  while (digits[end - 1] === '0') end--;
  const scale = Number(power) - fraction.length + (digits.length - end);
  return sign + digits.slice(0, end) + 'e' + scale;
}

function needsDigits(token) {
  const value = Number(token);
  if (!Number.isFinite(value) || Object.is(value, -0)) return true;
  if (Number.isInteger(value) && !Number.isSafeInteger(value)) return true;
  const display = String(value);
  return display !== token && decimalKey(token) !== decimalKey(display);
}

export function ambiguousNumberText(text) {
  return jsonNumber.test(text) && needsDigits(text);
}

export function parseInspectionJSON(json) {
  // Keep one parsed tree on browsers with or without JSON.parse reviver source support.
  // Mark protected tokens with a NUL in the temporary JSON. Escape a literal leading NUL
  // in a string value by doubling it. Property names stay intact. JSON requires NUL to
  // be written as \u0000, so even application strings starting with this mark round-trip.
  const tokens = /(?:"(?:[^"\\]|\\.)*"|(-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?))(\s*:)?/g;
  let marked = false;
  const protectedJSON = json.replace(tokens, (token, number, colon) => {
    if (colon) return token;
    if (number !== undefined) {
      if (!needsDigits(number)) return token;
      marked = true;
      return '"\\u0000' + number + '"';
    }
    if (!token.startsWith('"\\u0000')) return token;
    marked = true;
    return '"\\u0000' + token.slice(1);
  });
  if (!marked) return JSON.parse(json);
  return JSON.parse(protectedJSON, function (key, value) {
    if (typeof value !== 'string' || value[0] !== '\0') return value;
    if (value[1] !== '\0') markNumber(this, key);
    return value.slice(1);
  });
}
