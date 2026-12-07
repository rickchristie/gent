import {element} from './dom.js';

// The host owns authorization and retrieval. Inspecting metadata never starts a file request.
export function attachmentRefs(root, runId) {
  const refs = new Map();
  const visited = new WeakSet();
  const walk = value => {
    if (value === null || typeof value !== 'object' || visited.has(value)) return;
    visited.add(value);
    if (value.runId === runId && typeof value.id === 'string' && value.id &&
        typeof value.mimeType === 'string' && Number.isSafeInteger(value.sizeBytes) &&
        value.sizeBytes >= 0) {
      refs.set(JSON.stringify([value.id, value.mimeType]), value);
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
  function update(root, runId) {
    clear();
    const refs = attachmentRefs(root, runId);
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
