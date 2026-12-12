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

/**
 * Returns uncompressed bytes from an ArrayBuffer, transparently handling
 * gzip by checking the RFC 1952 magic header (0x1f 0x8b).
 *
 * Used by the slim cache to verify SHA-256 over the exact uncompressed
 * UTF-8 JSON bytes (matching Go's stt.BuildSlim) while still storing the
 * original gzip bytes in OPFS.
 */
export async function inflateGzipBytes(arrayBuffer: ArrayBuffer): Promise<Uint8Array<ArrayBuffer>> {
  const bytes = new Uint8Array(arrayBuffer);
  const isGzip = bytes.length >= 2 && bytes[0] === 0x1f && bytes[1] === 0x8b;
  if (!isGzip) return bytes;

  const ds = new DecompressionStream('gzip');
  const decompressedStream = new Response(arrayBuffer).body!.pipeThrough(ds);
  const decompressedBuffer = await new Response(decompressedStream).arrayBuffer();
  return new Uint8Array(decompressedBuffer);
}

/**
 * Computes lowercase 64-character hex SHA-256 over raw bytes.
 * Returns "" if Web Crypto is unavailable (e.g. non-localhost plain HTTP)
 * so callers can degrade gracefully.
 */
export async function sha256Hex(bytes: BufferSource): Promise<string> {
  if (!globalThis.crypto?.subtle) return '';
  const digest = await crypto.subtle.digest('SHA-256', bytes);
  return Array.from(new Uint8Array(digest))
    .map((b) => b.toString(16).padStart(2, '0'))
    .join('');
}
