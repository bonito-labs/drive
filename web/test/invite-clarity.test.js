import { test } from "node:test";
import assert from "node:assert/strict";
import { page } from "./dom.js";
import { h, render } from "../static/lib/html.js";
import { LinkWarnings, linkHeading } from "../static/views/people.js";

function renderWarnings(link) {
  const body = page();
  render(h(LinkWarnings, { link }), body);
  const cautions = body.all.filter((el) => el.localName === "p" && el.attributes.class?.split(" ").includes("caution")).map((el) => el.textContent);
  const muted = body.all.filter((el) => el.localName === "p" && el.attributes.class?.split(" ").includes("muted")).map((el) => el.textContent);
  const text = body.textContent;
  render(null, body);
  return { cautions, muted, text };
}

test("linkHeading and LinkWarnings explain host-only and private-network reachability without claiming public reachability", () => {
  assert.equal(linkHeading("http://127.0.0.1:7420/join#abc", "Send this link"), "Link for this computer only");
  assert.equal(linkHeading("http://127.0.0.1:7420/signin#abc", "Sign in another browser"), "Link for this computer only");
  const local = renderWarnings("http://127.0.0.1:7420/join#abc");
  assert.equal(local.cautions.length, 1);
  assert.match(local.cautions[0], /This link only works on this computer\./);
  assert.match(local.cautions[0], /enable network access and make a new link/);
  assert.equal(local.muted.length, 0);

  assert.equal(linkHeading("https://192.168.1.5:7421/join#abc.fp", "Send this link"), "Private network link");
  assert.equal(linkHeading("https://192.168.1.5:7421/signin#abc.fp", "Sign in another browser"), "Private network link");
  const privCert = renderWarnings("https://192.168.1.5:7421/signin#abc.fp");
  assert.equal(privCert.cautions.length, 1);
  assert.match(privCert.cautions[0], /Join the server’s network/);
  assert.match(privCert.cautions[0], /connect to its VPN/);
  assert.equal(privCert.muted.length, 1);
  assert.match(privCert.muted[0], /server's certificate; bonito join does not/);

  const privPlain = renderWarnings("http://10.0.0.5:7420/join#abc");
  assert.equal(privPlain.cautions.length, 1);
  assert.equal(privPlain.muted.length, 0);

  assert.equal(linkHeading("https://203.0.113.10:7421/join#abc.fp", "Send this link"), "Send this link");
  const pubCert = renderWarnings("https://203.0.113.10:7421/join#abc.fp");
  assert.equal(pubCert.cautions.length, 0);
  assert.equal(pubCert.muted.length, 1);
  assert.match(pubCert.muted[0], /server's certificate/);

  assert.equal(linkHeading("https://drive.example.com/join#abc", "Send this link"), "Send this link");
  assert.equal(linkHeading("https://drive.example.com/signin#abc", "Sign in another browser"), "Sign in another browser");
  const pub = renderWarnings("https://drive.example.com/join#abc");
  assert.equal(pub.text, "");
});
