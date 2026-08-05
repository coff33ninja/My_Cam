package com.mycam.app.probe

import android.media.MediaCodec
import android.media.MediaCodecInfo
import android.media.MediaFormat
import android.os.SystemClock
import android.util.Log
import com.mycam.app.control.SystemCheckResult
import java.util.Arrays

/**
 * Self-contained H.264 encode probe for the PC's E2E handshake
 * (docs/SPEC.md §15.2). Renders `samples` synthetic frames (a drifting
 * gradient — not a solid color, so the measured bitrate is realistic) and
 * encodes them with the hardware MediaCodec encoder at the requested
 * resolution/fps. Reports measured encode fps + bitrate. The live WebRTC
 * stream is never touched.
 */
object EncodeProbe {
    private const val TAG = "EncodeProbe"

    fun run(
        width: Int,
        height: Int,
        fps: Int,
        samples: Int,
        onComplete: (SystemCheckResult) -> Unit,
    ) {
        Thread {
            val w = width.coerceIn(160, 3840)
            val h = height.coerceIn(120, 2160)
            val rate = fps.coerceIn(5, 60)
            val frames = samples.coerceIn(1, 120)
            val started = SystemClock.elapsedRealtime()
            var ok = false
            var encodeFps = 0.0
            var bitrate = 0L
            var error = ""
            var codec: MediaCodec? = null
            try {
                val format = MediaFormat.createVideoFormat("video/avc", w, h).apply {
                    setInteger(
                        MediaFormat.KEY_COLOR_FORMAT,
                        MediaCodecInfo.CodecCapabilities.COLOR_FormatYUV420Flexible,
                    )
                    setInteger(MediaFormat.KEY_BIT_RATE, w * h * 24) // ~24 bpp/s baseline
                    setInteger(MediaFormat.KEY_FRAME_RATE, rate)
                    setInteger(MediaFormat.KEY_I_FRAME_INTERVAL, 1)
                    setInteger(
                        MediaFormat.KEY_BITRATE_MODE,
                        MediaCodecInfo.EncoderCapabilities.BITRATE_MODE_VBR,
                    )
                }
                codec = MediaCodec.createEncoderByType("video/avc")
                codec.configure(format, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE)
                codec.start()

                val ySize = w * h
                val frameSize = ySize * 3 / 2 // NV12
                val frame = ByteArray(frameSize)
                val info = MediaCodec.BufferInfo()
                var queued = 0
                var totalBytes = 0L
                var eosSent = false
                var eosReceived = false

                while (queued < frames || !eosReceived) {
                    val inIdx = codec.dequeueInputBuffer(10_000L)
                    if (inIdx >= 0) {
                        if (queued < frames) {
                            fillFrame(frame, w, h, queued * 0.35)
                            val buf = codec.getInputBuffer(inIdx) ?: continue
                            buf.clear()
                            buf.put(frame)
                            codec.queueInputBuffer(inIdx, 0, frameSize, queued * 1_000_000L / rate, 0)
                            queued++
                        } else if (!eosSent) {
                            codec.queueInputBuffer(
                                inIdx, 0, 0, queued * 1_000_000L / rate,
                                MediaCodec.BUFFER_FLAG_END_OF_STREAM,
                            )
                            eosSent = true
                        }
                    }

                    var drained = false
                    while (!drained) {
                        when (val outIdx = codec.dequeueOutputBuffer(info, 5_000L)) {
                            MediaCodec.INFO_TRY_AGAIN_LATER -> drained = true
                            MediaCodec.INFO_OUTPUT_FORMAT_CHANGED -> Unit
                            else -> {
                                if (info.flags and MediaCodec.BUFFER_FLAG_END_OF_STREAM != 0) {
                                    eosReceived = true
                                }
                                if (info.size > 0) totalBytes += info.size
                                codec.releaseOutputBuffer(outIdx, false)
                                drained = true
                            }
                        }
                    }
                }

                codec.stop()
                codec.release()
                codec = null
                val elapsedMs = SystemClock.elapsedRealtime() - started
                ok = queued == frames && elapsedMs > 0
                encodeFps = if (elapsedMs > 0) frames * 1000.0 / elapsedMs else 0.0
                bitrate = if (elapsedMs > 0) totalBytes * 8 * 1000 / elapsedMs else 0L
                Log.i(
                    TAG,
                    "probe ${w}x$h@$rate x$frames: ${"%.1f".format(encodeFps)} fps, $bitrate bps",
                )
            } catch (t: Throwable) {
                Log.w(TAG, "probe failed: ${t.message}")
                error = t.message ?: t.javaClass.simpleName
            } finally {
                codec?.release()
            }
            onComplete(SystemCheckResult(ok, encodeFps, bitrate, "h264", error, 0L))
        }.start()
    }

    /** Drifting diagonal gradient (motion across frames so VBR sees entropy). */
    private fun fillFrame(data: ByteArray, w: Int, h: Int, phase: Double) {
        var off = 0
        for (row in 0 until h) {
            val base = (128 + 110 * Math.sin(phase + row * 0.08)).toInt()
            for (col in 0 until w) {
                val v = base + ((col * 80) / w) - 40
                data[off++] = v.coerceIn(16, 235).toByte()
            }
        }
        Arrays.fill(data, w * h, data.size, 128.toByte())
    }
}
