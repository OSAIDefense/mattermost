const checks = [
  ["Mattermost ping", "/api/v4/system/ping", "GET"],
  ["SSO plugin", "/plugins/org.osaidefense.sso/v2/api/v1/status", "HEAD"],
  ["public-reader plugin", "/plugins/org.osaidefense.public-reader/", "HEAD"],
];

export async function waitForReadiness(port, upstream, timeoutMs = 75_000) {
  const deadline = Date.now() + timeoutMs;
  let pending = checks.map(([name]) => name);

  while (Date.now() < deadline) {
    const signal = AbortSignal.timeout(Math.max(1, Math.min(1_000, deadline - Date.now())));
    const passed = await Promise.all(checks.map(async ([, path, method]) => {
      try {
        const response = await port.fetch(new URL(path, upstream), { method, signal });
        await response.body?.cancel();
        return response.ok;
      } catch {
        return false;
      }
    }));
    pending = checks.filter((_, index) => !passed[index]).map(([name]) => name);
    if (pending.length === 0 && Date.now() < deadline) return;

    const remaining = deadline - Date.now();
    if (remaining > 0) await scheduler.wait(Math.min(250, remaining));
  }

  throw new Error("Mattermost startup readiness timed out: " + (pending.join(", ") || "deadline exceeded"));
}
