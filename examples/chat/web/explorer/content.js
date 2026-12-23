import {isAttachment} from './attachments.js';
import {inspectionFieldText} from './numbers.js';

export function partText(parts) {
  // An imported message can have native continuation only. Keep its original Parts in source.
  return (parts ?? []).map(part => {
    if (typeof part.Text === 'string') return part.Text;
    if (isAttachment(part)) {
      return `${part.mimeType} · ${part.sizeBytes} bytes`;
    }
    if (Array.isArray(part.Content)) return partText(part.Content);
    if (Array.isArray(part.Parts)) return partText(part.Parts);
    if (part.function) return `${part.function.name}(${part.function.arguments})`;
    if (Object.hasOwn(part, 'Data')) return inspectionFieldText(part, 'Data');
    return '[Native or media content — open source fields]';
  }).join('\n\n');
}

