package com.detour.vpn

import java.io.File
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream
import org.json.JSONObject

/** The saved account no longer works; only a new one can help. */
class WarpLoginException : IOException("Cloudflare refused this free server, delete it and add it again")

/**
 * Carries packets over Cloudflare WARP (MASQUE) through `libdetourwarp.so`,
 * a Go program run as a child process: see packages/detour_vpn/warp. It
 * exits when its stdin closes, so it never outlives this app.
 */
class WarpClient(private val helper: File, private val account: String) : Tunnel {
    private var process: Process? = null

    override val input: InputStream get() = process!!.inputStream
    override val output: OutputStream get() = process!!.outputStream
    override val address: String = JSONObject(account).getString("ipv4")
    override val prefix = 32
    override val mtu = 1280
    override val local = true

    fun connect() {
        val p = start(helper)
        process = p
        try {
            val reply = ask(p, JSONObject().put("op", "run").put("account", JSONObject(account)), CONNECT_TIMEOUT_MS)
            when (val error = reply.optString("error")) {
                "" -> return
                "login failed" -> throw WarpLoginException()
                else -> throw IOException(error)
            }
        } catch (e: Exception) {
            p.destroy()
            throw e
        }
    }

    override fun close() {
        process?.destroy()
    }

    companion object {
        private const val CONNECT_TIMEOUT_MS = 25_000L
        private const val REGISTER_TIMEOUT_MS = 30_000L

        fun helper(nativeLibraryDir: String) = File(nativeLibraryDir, "libdetourwarp.so")

        /** Registers a new WARP device and returns its account JSON, private key included. */
        fun register(helper: File): String {
            val p = start(helper)
            try {
                val reply = ask(p, JSONObject().put("op", "register"), REGISTER_TIMEOUT_MS)
                reply.optString("error").let { if (it.isNotEmpty()) throw IOException(it) }
                return reply.getJSONObject("account").toString()
            } finally {
                p.destroy()
            }
        }

        private fun start(helper: File): Process =
            ProcessBuilder(helper.path).redirectError(File("/dev/null")).start()

        /** Sends one JSON line and reads one back, giving up after [timeoutMs]. */
        private fun ask(p: Process, request: JSONObject, timeoutMs: Long): JSONObject {
            p.outputStream.write((request.toString() + "\n").toByteArray())
            p.outputStream.flush()
            val timer = Thread {
                try {
                    Thread.sleep(timeoutMs)
                    p.destroy()
                } catch (_: InterruptedException) {
                }
            }.apply { isDaemon = true; start() }
            try {
                // Byte by byte: packet frames follow the line, and must stay unread.
                val line = StringBuilder()
                while (true) {
                    val b = p.inputStream.read()
                    if (b < 0) throw IOException("Couldn't reach Cloudflare")
                    if (b == '\n'.code) break
                    line.append(b.toChar())
                }
                return JSONObject(line.toString())
            } finally {
                timer.interrupt()
            }
        }
    }
}
