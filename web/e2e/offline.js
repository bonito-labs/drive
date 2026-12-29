import { STATUS_CODES } from "node:http";

const exact = (message) => new RegExp("^" + message.replace(/[.*+?^${}()|[\]\\]/g, "\\$&") + "$");

export function expectStatus(problems, url, status) {
  problems.allow(exact(`Failed to load resource: the server responded with a status of ${status} (${STATUS_CODES[status]}) ${url}`));
}

/** Only the request this test deliberately disconnects may fail this way. */
export function disconnect(route, problems) {
  const url = route.request().url();
  problems.allow(exact(`Failed to load resource: net::ERR_CONNECTION_FAILED ${url}`));
  return route.abort("connectionfailed");
}
