// What the page accepts before anything is sent. The server decides again from
// the file's content; this only saves an upload and names the file that was refused.

export const ALLOWED = "JPEG, PNG or WebP";
/** For the file picker. Not a security check: dropped and pasted files bypass it. */
export const ACCEPT = "image/jpeg,image/png,image/webp,.jpg,.jpeg,.png,.webp";
export const MAX_BYTES = 64 << 20;

const ascii = (b: Uint8Array, at: number, s: string) => [...s].every((c, i) => b[at + i] === c.charCodeAt(0));

/** What the first bytes say the file is. */
export function sniff(b: Uint8Array): "jpeg" | "png" | "webp" | "heic" | "other" {
  if (b[0] === 0xff && b[1] === 0xd8 && b[2] === 0xff) return "jpeg";
  if (b[0] === 0x89 && ascii(b, 1, "PNG\r\n") && b[6] === 0x1a && b[7] === 0x0a) return "png";
  if (ascii(b, 0, "RIFF") && ascii(b, 8, "WEBP")) return "webp";
  if (ascii(b, 4, "ftyp") && ["heic", "heix", "hevc", "hevx", "heim", "heis", "mif1", "msf1"].some((brand) => ascii(b, 8, brand))) return "heic";
  return "other";
}

/** null if the file may be sent, else a sentence for the owner that names the file. */
export async function refusal(file: File): Promise<string | null> {
  const name = `"${file.name}"`;
  if (file.size === 0) return `${name} is empty. Only ${ALLOWED} photos can be added.`;
  if (file.size > MAX_BYTES) return `${name} is larger than ${MAX_BYTES >> 20} MB.`;
  const head = new Uint8Array(await file.slice(0, 16).arrayBuffer());
  switch (sniff(head)) {
    case "jpeg":
    case "png":
    case "webp":
      return null;
    case "heic":
      return `${name} is a HEIC photo, which is not supported. Only ${ALLOWED} photos can be added. Export it as JPEG first.`;
    default:
      return `${name} is not a supported photo. Only ${ALLOWED} photos can be added.`;
  }
}
