// What the Durable Object may do with its one Mattermost container. Releases
// are paused explicitly: the Worker never replaces a running container, and
// never starts a new release unless a pause saw the old one stopped.
//   maintenance: OSAI_MM_MAINTENANCE is "1" (the release pause)
//   running: the container reports running
//   stored: the image release recorded when this container was started
//   pausedFor: the release whose maintenance deploy saw no container running
//   release: this Worker's imageRelease
export function lifecycleStep({ maintenance, running, stored, pausedFor, release }) {
  if (maintenance) return running ? "stop" : "stopped";
  // A container started by another release (or before releases were
  // recorded) must be stopped by a pause first: fail closed, never overlap.
  // That holds after it stops by itself too (idle), and for a namespace that
  // has never run this release.
  if (running) return stored === release ? "serve" : "mismatch";
  // A recorded pause names the one release that may start next: once a
  // pause for another release has seen the container stopped, the release
  // that last ran needs its own pause again before it may restart.
  if (pausedFor !== undefined) return pausedFor === release ? "start" : "mismatch";
  return stored === release ? "start" : "mismatch";
}
