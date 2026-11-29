// Ferry's own subscription is the exits, not a relay. Before sign-in it shows
// as the Ferry address's host, or Ferry's /sub/<token>?f=cage; after it the
// backend compares with the subscription Ferry sent (ferryRelayIsFerry).
export const ferryOwnLink = (value, server) => {
  try {
    const u = new URL(value.trim());
    let ferryHost = "";
    try { ferryHost = new URL(server.trim()).host.toLowerCase(); } catch { /* no address yet */ }
    return u.host.toLowerCase() === ferryHost || /^\/sub\/[^/]+\/?$/.test(u.pathname) && u.searchParams.get("f") === "cage";
  } catch {
    return false;
  }
};
