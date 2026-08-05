package com.mycam.app.pairing

import android.util.Log
import androidx.camera.core.ImageProxy
import com.google.zxing.BarcodeFormat
import com.google.zxing.BinaryBitmap
import com.google.zxing.DecodeHintType
import com.google.zxing.MultiFormatReader
import com.google.zxing.PlanarYUVLuminanceSource
import com.google.zxing.common.HybridBinarizer
import com.mycam.app.capture.AnalysisFrameConsumer
import java.util.EnumSet

/**
 * QR pairing scanner (SPEC §4). Consumes CameraX analysis frames, copies the
 * tightly packed Y luminance plane into a ZXing PlanarYUVLuminanceSource and
 * decodes `mycam://pair?...` QR codes. Frames are always closed (no leak).
 */
class QrScanner(private val onResult: (String) -> Unit) : AnalysisFrameConsumer {

    companion object {
        private const val TAG = "QrScanner"
    }

    private val reader = MultiFormatReader().apply {
        setHints(
            mapOf(
                DecodeHintType.POSSIBLE_FORMATS to EnumSet.of(BarcodeFormat.QR_CODE),
                DecodeHintType.TRY_HARDER to true,
                DecodeHintType.CHARACTER_SET to "UTF-8",
            ),
        )
    }

    override fun onFrame(image: ImageProxy) {
        try {
            val w = image.width
            val h = image.height
            val plane = image.planes[0]
            val rowStride = plane.rowStride
            val buf = plane.buffer

            val luminance = ByteArray(w * h)
            var off = 0
            val row = ByteArray(rowStride)
            buf.position(0)
            for (y in 0 until h) {
                buf.position(y * rowStride)
                buf.get(row, 0, rowStride)
                System.arraycopy(row, 0, luminance, off, w)
                off += w
            }

            val src = PlanarYUVLuminanceSource(luminance, w, h, 0, 0, w, h, false)
            val result = reader.decodeWithState(BinaryBitmap(HybridBinarizer(src)))
            reader.reset()
            val text = result.text
            if (text.isNotEmpty()) {
                Log.i(TAG, "QR decoded: $text")
                onResult(text)
            }
        } catch (t: com.google.zxing.NotFoundException) {
            reader.reset()
        } catch (t: Throwable) {
            Log.w(TAG, "qr decode error: ${t.message}")
        } finally {
            image.close()
        }
    }
}
