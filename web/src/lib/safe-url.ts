/**
 * externalRef.url comes from an external system and is untrusted. Only http(s)
 * URLs may become a link; `javascript:`, `data:`, `vbscript:` and anything
 * unparsable render as plain text.
 */
export function safeHttpUrl(raw: string | undefined | null): string | null {
  if (!raw) return null;
  const trimmed = raw.trim();
  // WHATWG URL strips tabs/newlines inside the scheme ("java\nscript:"); refuse anything with control characters outright.
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f]/.test(trimmed)) return null;
  try {
    const url = new URL(trimmed);
    if (url.protocol !== "http:" && url.protocol !== "https:") return null;
    return url.href;
  } catch {
    return null;
  }
}
