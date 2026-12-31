import { test } from "node:test";
import assert from "node:assert/strict";
import { bucketAddress, describeBucket, supabaseEndpoint } from "../static/lib/bucket.js";

const direct = "https://abcdefghijklmnopqrst.storage.supabase.co/storage/v1/s3";

test("a Supabase project is found from whatever was copied", () => {
  for (const typed of ["abcdefghijklmnopqrst", " https://abcdefghijklmnopqrst.supabase.co/ ", "abcdefghijklmnopqrst.supabase.co", direct, "https://abcdefghijklmnopqrst.supabase.co/storage/v1/s3"]) {
    assert.equal(supabaseEndpoint(typed), direct, typed);
  }
  assert.equal(supabaseEndpoint("http://localhost:54321"), "http://localhost:54321/storage/v1/s3");
  for (const typed of ["", "my project", "abc", "https://supabase.com/dashboard/project/abcdefghijklmnopqrst", "ftp://abc.supabase.co"]) assert.equal(supabaseEndpoint(typed), "", typed);
});

test("a form becomes an address that the server takes", () => {
  const address = (...form) => bucketAddress(...form).address;
  assert.equal(address("aws", { place: "", bucket: " photos ", region: "eu-west-1" }), "s3://photos?region=eu-west-1");
  assert.equal(address("aws", { place: "left over", bucket: "s3://photos/team a/", region: "eu-west-1" }), "s3://photos/team%20a?region=eu-west-1");
  assert.equal(address("supabase", { place: "abcdefghijklmnopqrst", bucket: "files", region: "us-east-1" }), `s3://files?region=us-east-1&endpoint=${encodeURIComponent(direct)}`);
  assert.equal(address("other", { place: "https://s3.example.com/", bucket: "files", region: "" }), "s3://files?endpoint=https%3A%2F%2Fs3.example.com");
  assert.equal(bucketAddress("aws", { place: "", bucket: "a b", region: "x" }).field, "bucket");
  assert.equal(bucketAddress("aws", { place: "", bucket: "a", region: "" }).field, "region");
  assert.equal(bucketAddress("supabase", { place: "", bucket: "a", region: "x" }).field, "place");
  assert.equal(bucketAddress("other", { place: "s3.example.com", bucket: "a", region: "" }).field, "place");
});

test("a linked bucket is told apart by its service", () => {
  assert.deepEqual(describeBucket("s3://photos/team%20a?region=eu-west-1"), { name: "photos/team a", region: "eu-west-1", service: "AWS S3" });
  assert.equal(describeBucket(`s3://files?endpoint=${encodeURIComponent(direct)}`).service, "Supabase");
  assert.equal(describeBucket("s3://files?endpoint=http://127.0.0.1:9000").service, "127.0.0.1:9000");
  assert.equal(describeBucket("s3://files?endpoint=https://evil.example/supabase.co").service, "evil.example");
});
