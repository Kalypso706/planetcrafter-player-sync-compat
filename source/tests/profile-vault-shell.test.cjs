"use strict";

const assert = require("node:assert/strict");
const { createCipheriv, createDecipheriv, createHmac, randomBytes } = require("node:crypto");
const fs = require("node:fs/promises");
const os = require("node:os");
const path = require("node:path");
const { test } = require("node:test");
const { makeProfileVaultPoll, ownerKey } = require("../desktop-shell/profile-vault.cjs");

function monitorHarness({ enabled = true, needsKey = true, forged = false, token = randomBytes(32) } = {}) {
  const csrf = randomBytes(16).toString("hex");
  const origin = "http://127.0.0.1:48120";
  const seen = { reads: [], writes: [], audits: [], keyLoads: 0 };
  const key = randomBytes(32).toString("base64url");
  const mac = (domain, challenge, suffix = "") => createHmac("sha256", token)
    .update(`player-sync/vault/local/${domain}/v1\n${challenge}\n${csrf}${suffix}`).digest();
  const controls = { enabled, needsKey, loadKey: async () => key, stopping: false };
  const request = async (route, { method = "GET", headers, body }) => {
    assert.equal(route, "/api/profile-vault/key");
    assert.equal(headers.Origin, origin);
    assert.equal(headers["X-CSRF-Token"], csrf);
    assert.equal(Object.hasOwn(headers, "X-Profile-Vault-Desktop-Token"), false);
    const challenge = headers["X-Profile-Vault-Challenge"];
    assert.match(challenge, /^[0-9a-f]{64}$/);
    if (method === "GET") {
      seen.reads.push(challenge);
      const { enabled, needsKey } = controls;
      const proof = forged ? "0".repeat(64) :
        mac("response", challenge, "\n" + Number(enabled) + "\n" + Number(needsKey)).toString("hex");
      return { status: 200, body: JSON.stringify({ enabled, needsKey, proof }) };
    }
    assert.equal(method, "POST");
    assert.equal(challenge, seen.reads.at(-1));
    assert.equal(headers["Content-Type"], "application/json");
    assert.equal(headers["Content-Length"], Buffer.byteLength(body));
    assert.equal(body.includes(key), false);
    const { sealed } = JSON.parse(body);
    const packed = Buffer.from(sealed, "base64url");
    const cipher = createDecipheriv("aes-256-gcm", mac("request", challenge), packed.subarray(0, 12));
    cipher.setAuthTag(packed.subarray(-16));
    const plain = Buffer.concat([cipher.update(packed.subarray(12, -16)), cipher.final()]);
    seen.writes.push(JSON.parse(plain));
    return { status: 204 };
  };
  const poll = makeProfileVaultPoll({
    token, csrf, origin, request, audit: kind => seen.audits.push(kind),
    stopping: () => controls.stopping, loadKey: async () => {
      seen.keyLoads++;
      return controls.loadKey();
    }
  });
  return { poll, seen, key, controls };
}

test("profile identity is supplied only after opt-in and a verified fresh monitor challenge", async () => {
  const { poll, seen, controls, key } = monitorHarness({ enabled: false, needsKey: false });
  await poll();
  assert.equal(seen.keyLoads, 0);
  assert.deepEqual(seen.writes, []);
  controls.enabled = controls.needsKey = true;
  await poll();
  assert.equal(seen.keyLoads, 1);
  assert.equal(new Set(seen.reads).size, 3);
  assert.deepEqual(seen.writes, [{ status: "ready", key }]);
});

test("forged proof and unattested desktop cannot receive a key", async () => {
  const { poll, seen } = monitorHarness({ forged: true });
  await poll();
  await poll();
  assert.equal(seen.keyLoads, 0);
  assert.deepEqual(seen.writes, []);
  assert.deepEqual(seen.audits, ["profile-vault-key-transport-failed"]);
  const unattested = monitorHarness({ token: null });
  await unattested.poll();
  assert.deepEqual(unattested.seen.reads, []);
});

test("profile key poll coalesces while storage unlocks and rechecks consent", async () => {
  const { poll, seen, controls, key } = monitorHarness();
  let release;
  let confirmStarted;
  const started = new Promise(resolve => { confirmStarted = resolve; });
  controls.loadKey = () => new Promise(resolve => {
    release = resolve;
    confirmStarted();
  });
  const first = poll();
  await started;
  await poll();
  controls.enabled = controls.needsKey = false;
  release(key);
  await first;
  assert.equal(seen.keyLoads, 1);
  assert.equal(seen.reads.length, 2);
  assert.deepEqual(seen.writes, []);
});

test("a key store failure provisions a generic unavailable status without details", async () => {
  const { poll, seen, controls } = monitorHarness();
  controls.loadKey = async () => { throw new Error("test secret provider refused access"); };
  await poll();
  assert.deepEqual(seen.writes, [{ status: "unavailable" }]);
});

function mockStorage({ backend = "kwallet6", tag = "v11", available = true } = {}) {
  const osKey = randomBytes(32);
  return {
    getSelectedStorageBackend: () => backend,
    isAsyncEncryptionAvailable: async () => available,
    async encryptStringAsync(plain) {
      const iv = randomBytes(12);
      const cipher = createCipheriv("aes-256-gcm", osKey, iv);
      const ciphertext = Buffer.concat([cipher.update(plain, "utf8"), cipher.final()]);
      return Buffer.concat([Buffer.from(tag), iv, ciphertext, cipher.getAuthTag()]);
    },
    async decryptStringAsync(encoded) {
      const cipher = createDecipheriv("aes-256-gcm", osKey, encoded.subarray(3, 15), { authTagLength: 16 });
      cipher.setAuthTag(encoded.subarray(-16));
      return { result: Buffer.concat([cipher.update(encoded.subarray(15, -16)), cipher.final()]).toString("utf8") };
    }
  };
}

async function fixturePath(t) {
  const directory = await fs.mkdtemp(path.join(os.tmpdir(), "playersync-profile-key-test-"));
  t.after(async () => await fs.rm(directory, { recursive: true, force: true }));
  return path.join(directory, "owner");
}

test("owner key survives app restarts and races with only protected bytes on disk", async t => {
  const file = await fixturePath(t);
  const wallet = mockStorage();
  const [first, second] = await Promise.all([ownerKey(file, wallet, "linux"), ownerKey(file, wallet, "linux")]);
  assert.equal(first, second);
  assert.equal(await ownerKey(file, wallet, "linux"), first);
  assert.equal(Buffer.from(first, "base64url").length, 32);
  const encrypted = await fs.readFile(file);
  assert.equal(encrypted.includes(first), false);
  assert.equal(encrypted.subarray(0, 3).toString(), "v11");
  if (process.platform !== "win32") assert.equal((await fs.stat(file)).mode & 0o777, 0o600);
  assert.deepEqual(await fs.readdir(path.dirname(file)), ["owner"]);
});

test("unavailable and insecure Linux key providers cannot write a credential file", async t => {
  for (const config of [{ backend: "basic_text" }, { backend: "unknown" },
                         { tag: "v10" }, { available: false }]) {
    const file = await fixturePath(t);
    await assert.rejects(ownerKey(file, mockStorage(config), "linux"));
    await assert.rejects(fs.stat(file), { code: "ENOENT" });
  }
});

test("the Windows provider's v10 blob reopens and corrupt data does not replace it", async t => {
  const file = await fixturePath(t);
  const provider = mockStorage({ tag: "v10" });
  const first = await ownerKey(file, provider, "win32");
  assert.equal(await ownerKey(file, provider, "win32"), first);
  const corrupted = Buffer.from("v10corruptdata");
  await fs.writeFile(file, corrupted);
  await assert.rejects(ownerKey(file, provider, "win32"));
  assert.deepEqual(await fs.readFile(file), corrupted);
});
