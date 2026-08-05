package com.mycam.app.capture

import androidx.camera.core.ImageProxy
import org.webrtc.JavaI420Buffer
import org.webrtc.VideoFrame

/**
 * Converts a CameraX YUV_420_888 ImageProxy into a WebRTC I420 buffer,
 * handling the non-contiguous row/pixel strides some devices produce.
 * The returned buffer must be release()d by the caller (WebRTC's
 * VideoFrame takes ownership when constructed from it).
 */
object YuvConverter {
    fun imageToI420(image: ImageProxy): JavaI420Buffer {
        val width = image.width
        val height = image.height
        val planeY = image.planes[0]
        val planeU = image.planes[1]
        val planeV = image.planes[2]

        val buffer = JavaI420Buffer.allocate(width, height)
        copyPlane(planeY, buffer.getDataY())
        copyPlane(planeU, buffer.getDataU())
        copyPlane(planeV, buffer.getDataV())
        return buffer
    }

    private fun copyPlane(src: ImageProxy.PlaneProxy, dst: java.nio.ByteBuffer) {
        val srcBuf = src.buffer
        val rowStride = src.rowStride
        val pixelStride = src.pixelStride
        // dst is tightly packed (rowStride == width, pixelStride == 1).
        val height = srcBuf.remaining() / rowStride
        if (pixelStride == 1 && rowStride == dst.capacity() / height) {
            dst.put(srcBuf)
            dst.rewind()
            return
        }
        val row = ByteArray(rowStride)
        for (y in 0 until height) {
            srcBuf.position(y * rowStride)
            srcBuf.get(row, 0, rowStride)
            var x = 0
            var i = 0
            while (x < dst.capacity() / height && i < row.size) {
                dst.put(row[i])
                i += pixelStride
                x++
            }
        }
        dst.rewind()
    }

    fun toVideoFrame(buffer: JavaI420Buffer, rotationDegrees: Int, timestampNs: Long): VideoFrame =
        VideoFrame(buffer, rotationDegrees, timestampNs)
}
