package com.mycam.app.capture

import android.content.Context
import android.hardware.camera2.CameraMetadata
import android.hardware.camera2.CaptureRequest
import android.util.Log
import android.util.Size
import android.view.Surface
import androidx.camera.camera2.interop.Camera2Interop
import androidx.camera.core.Camera
import androidx.camera.core.CameraSelector
import androidx.camera.core.ImageAnalysis
import androidx.camera.core.Preview
import androidx.camera.lifecycle.ProcessCameraProvider
import androidx.camera.view.PreviewView
import androidx.lifecycle.LifecycleOwner
import com.google.common.util.concurrent.ListenableFuture
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlin.coroutines.resume

/**
 * CameraX capture controller. Binds a live [PreviewView] preview plus an
 * [ImageAnalysis] use case whose frames are dispatched to the active
 * [AnalysisFrameConsumer] (QR scanner while pairing, WebRTC sink while
 * streaming). Front/rear switching, torch and zoom go through
 * [CameraX.CameraControl]; resolution/fps changes rebind the analysis use
 * case so the encoder picks up the new negotiated settings.
 */
class CameraController(private val context: Context) {
    companion object {
        private const val TAG = "CameraController"
        private val DEFAULT_ANALYSIS_SIZE = Size(1920, 1080)
    }

    private var provider: ProcessCameraProvider? = null
    private var camera: Camera? = null
    private var analysis: ImageAnalysis? = null
    private var lensFacing = CameraSelector.LENS_FACING_BACK
    private var bound = false
    private var currentFps = 30

    // Last requested analysis geometry (kept stable across rebinds so a
    // rotation doesn't swap the logical WxH with the rotated buffer size).
    private var requestedWidth = DEFAULT_ANALYSIS_SIZE.width
    private var requestedHeight = DEFAULT_ANALYSIS_SIZE.height
    private var requestedFps = 30

    // Display rotation the upright buffers are produced for (Surface.ROTATION_*).
    private var targetRotation = Surface.ROTATION_0

    // Single analyzer thread reused across analysis rebinds; frames are
    // consumed sequentially on it (ImageAnalysis guarantees no overlap).
    private val analyzerExecutor: java.util.concurrent.Executor =
        java.util.concurrent.Executors.newSingleThreadExecutor()

    /** Currently configured analysis resolution (for capability reporting). */
    val analysisSize: Size get() = analysis?.resolutionInfo?.resolution ?: DEFAULT_ANALYSIS_SIZE

    val isFrontCamera: Boolean get() = lensFacing == CameraSelector.LENS_FACING_FRONT

    /**
     * Binds Preview + ImageAnalysis to [lifecycleOwner]. Call from the main
     * thread. The initial analysis resolution is [width]x[height].
     */
    suspend fun bind(
        previewView: PreviewView,
        lifecycleOwner: LifecycleOwner,
        consumer: AnalysisFrameConsumer,
        width: Int = DEFAULT_ANALYSIS_SIZE.width,
        height: Int = DEFAULT_ANALYSIS_SIZE.height,
        fps: Int = 30,
    ) {
        if (bound) return
        val p = ProcessCameraProvider.getInstance(context).await()
        provider = p
        if (p.hasCamera(selector())) {
            bindInternal(previewView, lifecycleOwner, consumer, width, height, fps)
        } else {
            Log.w(TAG, "no camera for selector, trying front")
            lensFacing = CameraSelector.LENS_FACING_FRONT
            bindInternal(previewView, lifecycleOwner, consumer, width, height, fps)
        }
    }

    private fun bindInternal(
        previewView: PreviewView,
        lifecycleOwner: LifecycleOwner,
        consumer: AnalysisFrameConsumer,
        width: Int,
        height: Int,
        fps: Int,
    ) {
        val p = provider ?: return
        requestedWidth = width
        requestedHeight = height
        requestedFps = fps
        val analysis = newAnalysis(consumer, width, height)
        val preview = Preview.Builder()
            .setTargetRotation(targetRotation)
            .apply {
                Camera2Interop.Extender(this)
                    .setCaptureRequestOption(
                        CaptureRequest.CONTROL_AF_MODE,
                        CameraMetadata.CONTROL_AF_MODE_CONTINUOUS_VIDEO,
                    )
            }
            .build()
            .also {
                it.surfaceProvider = previewView.surfaceProvider
            }
        currentFps = fps
        this.analysis = analysis
        p.unbindAll()
        camera = p.bindToLifecycle(lifecycleOwner, selector(), preview, analysis)
        bound = true
    }

    /** Switches between front and rear camera. */
    suspend fun switchCamera(
        previewView: PreviewView,
        lifecycleOwner: LifecycleOwner,
        consumer: AnalysisFrameConsumer,
    ): Boolean {
        lensFacing = if (lensFacing == CameraSelector.LENS_FACING_BACK) {
            CameraSelector.LENS_FACING_FRONT
        } else {
            CameraSelector.LENS_FACING_BACK
        }
        val p = provider ?: return false
        if (!p.hasCamera(selector())) {
            lensFacing = if (lensFacing == CameraSelector.LENS_FACING_FRONT) {
                CameraSelector.LENS_FACING_BACK
            } else {
                CameraSelector.LENS_FACING_FRONT
            }
            return false
        }
        bindInternal(previewView, lifecycleOwner, consumer, requestedWidth, requestedHeight, requestedFps)
        return true
    }

    /** Switches to a specific facing (set_source handling: "rear"|"front"|"external"). */
    fun setFacing(
        facing: String,
        previewView: PreviewView,
        lifecycleOwner: LifecycleOwner,
        consumer: AnalysisFrameConsumer,
    ): Boolean {
        val target = when (facing) {
            com.mycam.app.control.Facing.FRONT -> CameraSelector.LENS_FACING_FRONT
            com.mycam.app.control.Facing.REAR, com.mycam.app.control.Facing.EXTERNAL ->
                CameraSelector.LENS_FACING_BACK
            else -> return false
        }
        if (lensFacing == target) return true
        val p = provider ?: return false
        if (!p.hasCamera(CameraSelector.Builder().requireLensFacing(target).build())) return false
        lensFacing = target
        bindInternal(previewView, lifecycleOwner, consumer, requestedWidth, requestedHeight, requestedFps)
        return true
    }

    /** Rebinds ImageAnalysis at a new resolution/fps (set_quality handling). */
    fun setAnalysisResolution(
        previewView: PreviewView,
        lifecycleOwner: LifecycleOwner,
        consumer: AnalysisFrameConsumer,
        width: Int,
        height: Int,
        fps: Int,
    ) {
        if (!bound) return
        val size = Size(width.coerceAtLeast(160), height.coerceAtLeast(120))
        bindInternal(previewView, lifecycleOwner, consumer, size.width, size.height, fps.coerceAtLeast(5))
    }

    /**
     * Updates the display rotation (orientation change). Rebinds Preview and
     * ImageAnalysis so the upright buffers (and thus the encoded frames) match
     * the new device orientation. Safe to call before binding.
     */
    fun setRotation(
        previewView: PreviewView,
        lifecycleOwner: LifecycleOwner,
        consumer: AnalysisFrameConsumer,
        rotation: Int,
    ) {
        targetRotation = rotation
        if (!bound) return
        bindInternal(previewView, lifecycleOwner, consumer, requestedWidth, requestedHeight, requestedFps)
    }

    fun setTorch(on: Boolean) {
        camera?.cameraControl?.enableTorch(on)
    }

    fun setLinearZoom(ratio: Float) {
        camera?.cameraControl?.setLinearZoom(ratio.coerceIn(0f, 1f))
    }

    fun unbind() {
        provider?.unbindAll()
        bound = false
        camera = null
        analysis = null
    }

    fun isTorchAvailable(): Boolean = camera?.cameraInfo?.hasFlashUnit() ?: false

    private fun newAnalysis(
        consumer: AnalysisFrameConsumer,
        width: Int,
        height: Int,
    ): ImageAnalysis = ImageAnalysis.Builder()
        .setBackpressureStrategy(ImageAnalysis.STRATEGY_KEEP_ONLY_LATEST)
        .setTargetResolution(Size(width, height))
        .setTargetRotation(targetRotation)
        // Physically rotate the buffers so rotationDegrees is 0 and the
        // H.264 stream is upright on the PC (Pion/ffmpeg ignore RTP-level
        // rotation metadata, so it must be in the pixels, not metadata).
        .setOutputImageRotationEnabled(true)
        .apply {
            Camera2Interop.Extender(this)
                .setCaptureRequestOption(
                    CaptureRequest.CONTROL_AF_MODE,
                    CameraMetadata.CONTROL_AF_MODE_CONTINUOUS_VIDEO,
                )
        }
        .build()
        .also { it.setAnalyzer(analyzerExecutor, consumer::onFrame) }

    private fun selector(): CameraSelector =
        CameraSelector.Builder().requireLensFacing(lensFacing).build()
}

private suspend fun <T> ListenableFuture<T>.await(): T =
    suspendCancellableCoroutine { cont ->
        addListener({ cont.resume(get()) }, java.util.concurrent.Executors.newSingleThreadExecutor())
    }
