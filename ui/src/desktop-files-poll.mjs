// How long until the app asks again for Claude Desktop's file requests.
// - With the Cage window hidden nobody can answer a request, and every poll
//   makes the guest inspect its application windows. Downloads still arrive.
// - With no Desktop running there is nothing to ask for; one opened in the app
//   is asked again at once (viewed), others are found within 15 seconds.
export function desktopFilesPollDelay({ failures = 0, windowVisible = true, running = true, viewed = false } = {}) {
  const pause = !running && !(viewed && windowVisible) ? 15000 : windowVisible ? 1500 : 4500;
  return Math.min(pause * 2 ** Math.min(failures, 4), 15000);
}
