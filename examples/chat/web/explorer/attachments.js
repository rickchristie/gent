import {element} from './dom.js';

// The host owns authorization and retrieval. Inspecting metadata never starts a file request.
const uuid = /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/;
const sha256 = /^[a-f0-9]{64}$/;

export function isAttachment(value) {
  // Gent supplies sha256 for both UUIDs and the digest keys in earlier v4 archives.
  return typeof value.id === 'string' && typeof value.sha256 === 'string' &&
    sha256.test(value.sha256) && (uuid.test(value.id) || value.id === value.sha256) &&
    typeof value.mimeType === 'string' && Number.isSafeInteger(value.sizeBytes) &&
    value.sizeBytes >= 0;
}

export function attachmentRefs(root) {
  const refs = new Map();
  const visited = new WeakSet();
  const walk = value => {
    if (value === null || typeof value !== 'object' || visited.has(value)) return;
    visited.add(value);
    if (isAttachment(value)) {
      refs.set(value.id, value);
      return;
    }
    for (const child of Object.values(value)) walk(child);
  };
  walk(root);
  return [...refs.values()];
}

export function attachmentList(fetchAttachment) {
  const node = element('section', 'ge-attachments');
  let pending;
  let url;
  function clear() {
    pending?.abort();
    pending = undefined;
    if (url) URL.revokeObjectURL(url);
    url = undefined;
  }
  function update(root) {
    clear();
    const refs = attachmentRefs(root);
    node.hidden = !refs.length;
    node.replaceChildren();
    if (!refs.length) return;
    node.append(element('h5', '', 'Attachments'));
    const preview = element('div', 'ge-file-preview');
    preview.setAttribute('aria-live', 'polite');
    for (const ref of refs) {
      const row = element('div', 'ge-file');
      row.append(element('span', '', ref.mimeType + ' · ' + ref.sizeBytes + ' bytes'));
      if (fetchAttachment) {
        const button = element('button', '', 'Open file');
        button.type = 'button';
        button.addEventListener('click', async () => {
          clear();
          const controller = new AbortController();
          pending = controller;
          preview.textContent = 'Loading file…';
          try {
            const file = await fetchAttachment(ref, controller.signal);
            if (controller.signal.aborted) return;
            if (!(file instanceof Blob) || file.size !== ref.sizeBytes) {
              throw new Error('The file size differs from the saved attachment.');
            }
            if (!globalThis.crypto?.subtle) {
              throw new Error('Use HTTPS or localhost to verify the attachment.');
            }
            const hash = await crypto.subtle.digest('SHA-256', await file.arrayBuffer());
            if (controller.signal.aborted) return;
            const digest = Array.from(new Uint8Array(hash),
              byte => byte.toString(16).padStart(2, '0')).join('');
            if (digest !== ref.sha256) {
              throw new Error('The file digest differs from the saved attachment.');
            }
            const raster = ['image/png', 'image/jpeg', 'image/webp', 'image/gif']
              .includes(ref.mimeType);
            // A download endpoint can serve every file as octet-stream. Use the saved type
            // only for supported raster previews. Other types remain downloads.
            url = URL.createObjectURL(raster ? file.slice(0, file.size, ref.mimeType) : file);
            const link = element('a', '', 'Download file');
            link.href = url;
            link.download = ref.id;
            preview.replaceChildren(link);
            if (raster) {
              const image = element('img');
              image.src = url;
              image.alt = 'Selected attachment';
              preview.prepend(image);
            }
          } catch (error) {
            if (!controller.signal.aborted) preview.textContent = error.message;
          }
        });
        row.append(button);
      }
      node.append(row);
    }
    node.append(preview);
  }
  return {node, update, clear};
}
