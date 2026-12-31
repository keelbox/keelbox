// Parse the rendered module unchanged. Supply only the two imports it needs.
import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { SourceTextModule, SyntheticModule } from "node:vm"

const [mode, notify] = process.argv.slice(2)
const sent = []
function spawn(bin, args) {
  assert.equal(bin, "/usr/local/bin/keelbox")
  assert.deepEqual(args, ["event", "--from", "opencode"])
  return { on() {}, stdin: { on() {}, end(line) { sent.push(JSON.parse(line)) } } }
}
const plugin = new SourceTextModule(readFileSync(0, "utf8"))
await plugin.link(name => {
  if (name === "@opencode/plugin") return new SyntheticModule(["Plugin"], function () {
    this.setExport("Plugin", { define: p => p })
  })
  assert.equal(name, "node:child_process")
  return new SyntheticModule(["spawn"], function () { this.setExport("spawn", spawn) })
})
await plugin.evaluate()
assert.equal(plugin.namespace.default.id, "keelbox")

const done = "session.execution.succeeded", failed = "session.execution.failed", ask = "permission.asked"
const events = [[done, "child"], [failed, "child"], [ask, "child"], [done, "gone"], [done, "a"], [failed, "b"], [ask, "gone"]]
for (const directory of ["/a", "/b"]) {
  let evaluate
  const stop = await plugin.namespace.default.setup({
    location: { directory },
    permission: { hook(name, fn) { assert.equal(name, "evaluate"); evaluate = fn } },
    session: { async get({ sessionID }) {
      if (sessionID === "gone") throw Error("deleted")
      const parentID = sessionID === "child" ? "a" : undefined
      return { parentID, location: { directory: "/" + (parentID ?? sessionID) } }
    } },
    event: { async *subscribe({ types }) {
      for (const [type, sessionID] of events) {
        const location = type === ask && sessionID === "gone" ? { directory: "/b" } : undefined
        if (types.includes(type)) yield { type, location, data: { sessionID, message: "private" } }
      }
    } },
  })
  for (const action of ["shell", "external_directory", "edit"]) {
    for (const effect of ["ask", "allow", "deny"]) {
      const event = { action, effect }
      await evaluate?.(event)
      const expected = { manual: "ask", full: "allow", auto: effect }
      assert.equal(event.effect, effect === "deny" ? effect : expected[mode])
    }
  }
  await new Promise(resolve => setImmediate(resolve))
  stop?.()
}
assert.deepEqual(sent, notify === "true" ? [
  { hook_event_name: ask, session_id: "child" },
  { hook_event_name: done, session_id: "a" },
  { hook_event_name: failed, session_id: "b" },
  { hook_event_name: ask, session_id: "gone" },
] : [])
