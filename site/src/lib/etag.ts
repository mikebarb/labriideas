// src/lib/etag.ts
//
// Shared ETag normalization for catalogStore and abstractStore.
//
// HTTP ETag headers carry surrounding quotes (and optionally a weak "W/"
// prefix) per RFC 7232. Storing and sending the bare unquoted token avoids
// "%22" noise in query strings and keeps localStorage consistent, while
// normalizing on BOTH read and write lets existing browsers with quoted
// values in localStorage transition seamlessly without clearing storage.

export function normalizeETag(value: string | null | undefined): string {
  if (!value) return '';
  return value
    .trim()
    .replace(/^W\//, '')
    .trim()
    .replace(/^"|"$/g, '')
    .trim();
}
