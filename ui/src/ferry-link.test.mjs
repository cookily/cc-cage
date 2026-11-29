import test from "node:test";
import assert from "node:assert/strict";
import { ferryOwnLink } from "./ferry-link.mjs";

const server = "https://kova.crossai.top:8443";

test("Ferry's own subscription is refused as the relay", () => {
  assert.equal(ferryOwnLink("https://kova.crossai.top:8443/sub/abc?f=cage", server), true);
  assert.equal(ferryOwnLink(" https://KOVA.crossai.top:8443/anything ", server), true);
  // Served from another address (Ferry's sub_url) but still Ferry's: /sub/<token>?f=cage.
  assert.equal(ferryOwnLink("https://sub.example.com/sub/abc?f=cage", server), true);
});

test("an airport's subscription is not mistaken for Ferry's", () => {
  assert.equal(ferryOwnLink("https://v4umy.no-mad-sub.one/link/x?clash=3&extend=1", server), false);
  assert.equal(ferryOwnLink("https://airport.example.net/sub/abc?clash=1", server), false);
  assert.equal(ferryOwnLink("https://kova.crossai.top/sub/abc", server), false);
  assert.equal(ferryOwnLink("not a link", server), false);
  assert.equal(ferryOwnLink("https://airport.example.net/sub/abc", ""), false);
});
