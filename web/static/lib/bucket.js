/* The address of a bucket, as the server takes it, and what people type for it. */

const NAME = /^[a-z0-9][a-z0-9._-]*$/i;

/** The address of a project's storage, from its ID, its URL or the endpoint Supabase shows. */
export function supabaseEndpoint(text) {
  const typed = text.trim();
  if (/^[a-z0-9]{16,}$/.test(typed)) return `https://${typed}.storage.supabase.co/storage/v1/s3`;
  const url = parsed(typed.includes("://") ? typed : `https://${typed}`);
  if (!url || !url.hostname.includes(".") && url.hostname !== "localhost") return "";
  const project = url.hostname.match(/^([a-z0-9]+)\.(?:storage\.)?supabase\.co$/)?.[1];
  if (project) return `https://${project}.storage.supabase.co/storage/v1/s3`;
  if (/(^|\.)supabase\.(co|com)$/.test(url.hostname)) return "";
  return `${url.origin}/storage/v1/s3`;
}

function parsed(text) {
  try {
    const url = new URL(text);
    return /^https?:$/.test(url.protocol) && !url.username && !url.password ? url : null;
  } catch {
    return null;
  }
}

/**
 * @param {"supabase"|"aws"|"other"} service
 * @param {{place: string, bucket: string, region: string}} typed `bucket` may have a folder after a slash
 * @returns {{address?: string, field?: string, error?: string}} what is wrong names its field
 */
export function bucketAddress(service, { place, bucket, region }) {
  let endpoint = "";
  if (service === "supabase") {
    endpoint = supabaseEndpoint(place);
    if (!endpoint) return { field: "place", error: "Enter the project’s ID or its URL, such as abc.supabase.co." };
  } else if (service === "other") {
    const url = parsed(place.trim());
    if (!url || url.search || url.hash) return { field: "place", error: "Enter an address that starts with https://." };
    endpoint = url.href.replace(/\/$/, "");
  }
  const [name, ...folder] = bucket.trim().replace(/^s3:\/\//, "").replace(/\/+$/, "").split("/");
  if (!NAME.test(name)) return { field: "bucket", error: "Enter the bucket’s name. It has only letters, digits, dots, dashes and underscores." };
  if (service !== "other" && !region.trim()) return { field: "region", error: "Enter the region the bucket is in." };
  const query = [region.trim() && `region=${encodeURIComponent(region.trim())}`, endpoint && `endpoint=${encodeURIComponent(endpoint)}`].filter(Boolean).join("&");
  return { address: `s3://${[name, ...folder.map(encodeURIComponent)].join("/")}${query && `?${query}`}` };
}

/** What to call a bucket that is linked. */
export function describeBucket(address) {
  const [path, query = ""] = address.replace(/^s3:\/\//, "").split("?");
  const about = new URLSearchParams(query);
  const host = parsed(about.get("endpoint") ?? "")?.host ?? "";
  let name = path;
  try { name = decodeURIComponent(path); } catch { /* show it as it is */ }
  return { name, region: about.get("region") ?? "", service: !host ? "AWS S3" : /\.supabase\.co$/.test(host) ? "Supabase" : host };
}
