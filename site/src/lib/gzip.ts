// src/lib/gzip.ts
//
// Shared gzip + base64 helpers.
//
// The catalogue and the abstract index are both served as gzipped JSON,
// and both are cached in localStorage as base64. These helpers were
// previously private to catalogStore.ts; they are extracted here so the
// abstracts store can use the identical pipeline without duplicating it
// (and without a circular import between the two stores).

export function base64ToArrayBuffer(base64: string): ArrayBuffer {
  const binaryString = window.atob(base64);
  const bytes = new Uint8Array(binaryString.length);
  for (let i = 0; i < binaryString.length; i++) {
    bytes[i] = binaryString.charCodeAt(i);
  }
  return bytes.buffer;
}

export function arrayBufferToBase64(buffer: ArrayBuffer): string {
  let binary = '';
  const bytes = new Uint8Array(buffer);
  for (let i = 0; i < bytes.byteLength; i++) {
    binary += String.fromCharCode(bytes[i]);
  }
  return window.btoa(binary);
}

/**
 * Parse an ArrayBuffer as JSON, transparently handling gzip.
 *
 * Tries raw JSON first (the browser may have auto-decompressed via * Content-Encoding), then falls back to DecompressionStream('gzip').
 */
export async function inflateGzipJson(arrayBuffer: ArrayBuffer): Promise<any> {
  // 1. Raw JSON (browser auto-decompressed)?
  try {
    return JSON.parse(new TextDecoder().decode(arrayBuffer));
  } catch {
    // Not valid JSON — it must be gzipped. Continue to step 2.
  }

  // 2. Gzip
  try {
    const ds = new DecompressionStream('gzip');
    const decompressedStream = new Response(arrayBuffer).body!.pipeThrough(ds);
    const blob = await new Response(decompressedStream).blob();
    return JSON.parse(await blob.text());
  } catch (gzipError) {
    console.error('inflateGzipJson: data is neither raw JSON nor valid gzip.', gzipError);
    throw new Error('Data is corrupted or in an unexpected format.');
  }
}

/** Decode a base64-encoded (possibly gzipped) JSON payload. */
export async function inflateBase64Json(base64: string): Promise<any> {
  return inflateGzipJson(base64ToArrayBuffer(base64));
}
