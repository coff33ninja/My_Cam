package com.mycam.app.ui

import android.animation.ValueAnimator
import android.content.Context
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.util.AttributeSet
import android.view.View
import com.mycam.app.R

/**
 * Square QR scan frame drawn over the live preview while pairing: a dimmed
 * scrim with a clear square in the middle, corner brackets, and an animated
 * scanning line, so it is obvious the app is scanning and where to point it.
 */
class QrScanOverlayView @JvmOverloads constructor(
    context: Context,
    attrs: AttributeSet? = null,
) : View(context, attrs) {

    private val density = resources.displayMetrics.density
    private val hint = context.getString(R.string.scan_hint)

    private val scrimPaint = Paint().apply { color = Color.argb(120, 0, 0, 0) }
    private val bracketPaint = Paint().apply {
        color = Color.WHITE
        style = Paint.Style.STROKE
        strokeWidth = 4f * density
        strokeCap = Paint.Cap.ROUND
    }
    private val linePaint = Paint().apply {
        color = Color.rgb(79, 195, 247)
        strokeWidth = 3f * density
    }
    private val hintPaint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        color = Color.WHITE
        textSize = 14f * density
        textAlign = Paint.Align.CENTER
    }

    private val animator = ValueAnimator.ofFloat(0f, 1f).apply {
        duration = 2000
        repeatCount = ValueAnimator.INFINITE
        addUpdateListener {
            lineProgress = it.animatedValue as Float
            invalidate()
        }
    }

    private var lineProgress = 0f

    override fun onVisibilityChanged(changedView: View, visibility: Int) {
        super.onVisibilityChanged(changedView, visibility)
        if (visibility == VISIBLE) startScanLine() else stopScanLine()
    }

    override fun onAttachedToWindow() {
        super.onAttachedToWindow()
        if (visibility == VISIBLE) startScanLine()
    }

    override fun onDetachedFromWindow() {
        stopScanLine()
        super.onDetachedFromWindow()
    }

    private fun startScanLine() {
        if (!animator.isStarted) animator.start()
    }

    private fun stopScanLine() {
        if (animator.isStarted) animator.cancel()
    }

    override fun onDraw(canvas: Canvas) {
        super.onDraw(canvas)
        val w = width.toFloat()
        val h = height.toFloat()
        val frame = w * 0.7f
        val left = (w - frame) / 2f
        val top = (h - frame) / 2f
        val right = left + frame
        val bottom = top + frame
        val corner = frame * 0.2f
        val pad = 8f * density

        canvas.drawRect(0f, 0f, w, top, scrimPaint)
        canvas.drawRect(0f, top, left, bottom, scrimPaint)
        canvas.drawRect(right, top, w, bottom, scrimPaint)
        canvas.drawRect(0f, bottom, w, h, scrimPaint)

        val b = bracketPaint
        canvas.drawLine(left, top + corner, left, top, b)
        canvas.drawLine(left, top, left + corner, top, b)
        canvas.drawLine(right - corner, top, right, top, b)
        canvas.drawLine(right, top, right, top + corner, b)
        canvas.drawLine(left, bottom - corner, left, bottom, b)
        canvas.drawLine(left, bottom, left + corner, bottom, b)
        canvas.drawLine(right - corner, bottom, right, bottom, b)
        canvas.drawLine(right, bottom, right, bottom - corner, b)

        val lineY = top + lineProgress * frame
        canvas.drawLine(left + pad, lineY, right - pad, lineY, linePaint)

        canvas.drawText(hint, w / 2f, bottom + 36f * density, hintPaint)
    }
}
