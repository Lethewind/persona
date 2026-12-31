package assistantwire

// CapabilityChannelProxyPreserve says the live default manager understands proxy_changed and preserves a stored
// credentialed proxy when the settings view's masked value is echoed, or when a client explicitly sends
// proxy_changed:false. Launcher updates keep their omitted-field preservation; a channel full PUT without
// proxy_changed:false treats omission as a clear for installed Android clients. The Hub derives the public feature
// only from the connected default manager's hello capabilities: a new Hub with an older independent manager must not
// advertise it, and an extension report or an ordinary manager feature cannot enable it.
const CapabilityChannelProxyPreserve = "channel_proxy_preserve_v1"
