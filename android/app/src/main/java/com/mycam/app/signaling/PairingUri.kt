package com.mycam.app.signaling

/**
 * Parses the pairing URI the PC renders as a QR code (docs/SPEC.md §5):
 *
 *     mycam://pair?v=1&host=<pc-lan-ip>&port=<port>&token=<single-use-token>
 *
 * and derives the WebSocket signaling URL.
 */
data class PairingUri(
    val host: String,
    val port: Int,
    val token: String,
) {
    /** ws://host:port/ws?token=... — the token authenticates the WS handshake. */
    fun webSocketUrl(): String = "ws://$host:$port/ws?token=$token"

    companion object {
        fun parse(raw: String): PairingUri? {
            val trimmed = raw.trim()
            if (!trimmed.startsWith("mycam://pair")) return null
            val queryStart = trimmed.indexOf('?')
            if (queryStart < 0) return null
            val query = trimmed.substring(queryStart + 1)
            val params = HashMap<String, String>()
            for (pair in query.split('&')) {
                val eq = pair.indexOf('=')
                if (eq < 0) continue
                params[pair.substring(0, eq)] = pair.substring(eq + 1)
            }
            val host = params["host"]?.takeIf { it.isNotEmpty() } ?: return null
            val port = params["port"]?.toIntOrNull()?.takeIf { it in 1..65535 } ?: return null
            val token = params["token"]?.takeIf { it.isNotEmpty() } ?: return null
            if (params["v"] != "1") return null
            return PairingUri(host, port, token)
        }
    }
}
