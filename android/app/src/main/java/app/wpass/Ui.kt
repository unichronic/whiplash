package app.wpass

import android.content.Context
import android.content.res.Configuration
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.graphics.drawable.LayerDrawable
import android.text.SpannableStringBuilder
import android.text.Spanned
import android.text.style.RelativeSizeSpan
import android.text.style.StyleSpan
import android.util.TypedValue
import android.view.Gravity
import android.widget.TextView
import java.time.LocalDate
import java.time.OffsetDateTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter

/**
 * Neo-brutalist look: flat bright fills, thick ink outlines and hard offset
 * shadows, heavy titles. Light (cream paper) and dark follow the system.
 */
object Ui {
    class Pal(
        val bg: Int, val bar: Int, val title: Int, val text: Int, val sub: Int, val divider: Int,
        /** accent for text: labels, links */
        val green: Int, val badge: Int, val badgeText: Int, val wallpaper: Int,
        val bubbleIn: Int, val bubbleOut: Int, val chip: Int, val chipOn: Int, val chipOnText: Int,
        val field: Int, val dateChip: Int, val dark: Boolean,
        /** outlines and shadows */
        val ink: Int,
        /** primary buttons, selected chips, and the text on them */
        val accent: Int, val onAccent: Int,
    )

    private const val INK = 0xFF111111.toInt()
    private const val YELLOW = 0xFFFFD23F.toInt()
    private const val PINK = 0xFFFF7AA2.toInt()

    private val LIGHT = Pal(
        bg = 0xFFFFF4E0.toInt(), bar = 0xFFFFF4E0.toInt(), title = INK, text = INK,
        sub = 0xFF5F584A.toInt(), divider = 0x33111111, green = 0xFF2347E8.toInt(),
        badge = PINK, badgeText = INK, wallpaper = 0xFFFFF4E0.toInt(),
        bubbleIn = 0xFFFFFFFF.toInt(), bubbleOut = 0xFFB9F3E4.toInt(), chip = 0xFFFFFFFF.toInt(),
        chipOn = YELLOW, chipOnText = INK, field = 0xFFFFFFFF.toInt(),
        dateChip = 0xFFFFFFFF.toInt(), dark = false, ink = INK, accent = YELLOW, onAccent = INK,
    )
    private val DARK = Pal(
        bg = 0xFF15151B.toInt(), bar = 0xFF15151B.toInt(), title = 0xFFF6F0E4.toInt(), text = 0xFFF6F0E4.toInt(),
        sub = 0xFFA9A398.toInt(), divider = 0x33F6F0E4, green = YELLOW,
        badge = PINK, badgeText = INK, wallpaper = 0xFF15151B.toInt(),
        bubbleIn = 0xFF24242E.toInt(), bubbleOut = 0xFF243F5C.toInt(), chip = 0xFF24242E.toInt(),
        chipOn = YELLOW, chipOnText = INK, field = 0xFF24242E.toInt(),
        dateChip = 0xFF24242E.toInt(), dark = true, ink = 0xFFE9E2D4.toInt(), accent = YELLOW, onAccent = INK,
    )

    lateinit var p: Pal
    private var density = 1f

    fun init(ctx: Context) {
        val night = ctx.resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK
        p = if (night == Configuration.UI_MODE_NIGHT_YES) DARK else LIGHT
        density = ctx.resources.displayMetrics.density
    }

    fun dp(v: Int) = (v * density).toInt()

    /** Outlined shape: the base of every chip, field and badge. */
    fun round(color: Int, radiusDp: Int) = GradientDrawable().apply {
        setColor(color)
        cornerRadius = dp(minOf(radiusDp, 12)).toFloat()
        setStroke(dp(2), p.ink)
    }

    private const val SHADOW = 4

    /** Outlined shape on a hard offset shadow. Content keeps clear of the shadow via [shadowPad]. */
    fun brutal(color: Int, radiusDp: Int = 10, radii: FloatArray? = null): LayerDrawable {
        fun shape(c: Int, stroke: Boolean) = GradientDrawable().apply {
            setColor(c)
            if (radii != null) cornerRadii = radii else cornerRadius = dp(radiusDp).toFloat()
            if (stroke) setStroke(dp(2), p.ink)
        }
        val s = dp(SHADOW)
        return LayerDrawable(arrayOf(shape(p.ink, false), shape(color, true))).apply {
            setLayerInset(0, s, s, 0, 0)
            setLayerInset(1, 0, 0, s, s)
        }
    }

    /** Extra right/bottom padding so text never sits on a [brutal] shadow. */
    fun shadowPad() = dp(SHADOW)

    /** Chat bubble: outlined, shadowed, one square corner on the sender's side. */
    fun bubble(color: Int, outgoing: Boolean): LayerDrawable {
        val r = dp(10).toFloat()
        return brutal(color, radii = if (outgoing) floatArrayOf(r, r, 0f, 0f, r, r, r, r) else floatArrayOf(0f, 0f, r, r, r, r, r, r))
    }

    /** Small filled label in a chat's colour, e.g. the chat name on a timeline row. */
    fun tag(ctx: Context, s: String) = text(ctx, s, 11.5f, INK, bold = true).apply {
        maxLines = 1
        setPadding(dp(7), dp(1), dp(7), dp(1))
        background = round(colorFor(s), 6)
    }

    /** Heavy type for screen titles. */
    val heavy: Typeface by lazy { Typeface.create("sans-serif-black", Typeface.NORMAL) }

    fun text(ctx: Context, s: CharSequence = "", sp: Float = 16f, color: Int = p.text, bold: Boolean = false) =
        TextView(ctx).apply {
            text = s
            setTextSize(TypedValue.COMPLEX_UNIT_SP, sp)
            setTextColor(color)
            if (bold) typeface = Typeface.create("sans-serif-medium", Typeface.NORMAL)
        }

    private val avatarColors = intArrayOf(
        YELLOW, PINK, 0xFF7AB8FF.toInt(), 0xFF7BE0A5.toInt(),
        0xFFB79CFF.toInt(), 0xFFFF9F5A.toInt(), 0xFF5ED6D0.toInt(),
    )

    /** A chat's colour: avatar background and its name label in summaries. */
    fun colorFor(name: String) = avatarColors[Math.floorMod(name.hashCode(), avatarColors.size)]

    /** Outlined rounded-square avatar with the chat's initial; colour fixed per name. */
    fun avatar(ctx: Context, name: String, sizeDp: Int = 48) = TextView(ctx).apply {
        text = name.trim().firstOrNull { it.isLetterOrDigit() }?.uppercase() ?: name.trim().take(1).ifEmpty { "#" }
        gravity = Gravity.CENTER
        setTextColor(INK)
        setTextSize(TypedValue.COMPLEX_UNIT_SP, sizeDp / 2.4f)
        typeface = heavy
        background = round(colorFor(name), sizeDp / 4)
    }

    /** The little Markdown the prompts ask for: ## headings, - bullets, **bold**. */
    fun md(src: String): CharSequence {
        val out = SpannableStringBuilder()
        for ((i, raw) in src.trim().lines().withIndex()) {
            if (i > 0) out.append('\n')
            var line = raw
            val heading = line.startsWith("#")
            if (heading) line = line.trimStart('#').trim()
            if (line.trimStart().startsWith("- ") || line.trimStart().startsWith("* ")) {
                line = "•  " + line.trimStart().substring(2)
            }
            val start = out.length
            var rest = line
            while (true) {
                val a = rest.indexOf("**")
                val b = if (a >= 0) rest.indexOf("**", a + 2) else -1
                if (a < 0 || b < 0) { out.append(rest); break }
                out.append(rest, 0, a)
                val s = out.length
                out.append(rest, a + 2, b)
                out.setSpan(StyleSpan(Typeface.BOLD), s, out.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                rest = rest.substring(b + 2)
            }
            if (heading) {
                out.setSpan(StyleSpan(Typeface.BOLD), start, out.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
                out.setSpan(RelativeSizeSpan(1.08f), start, out.length, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
            }
        }
        return out
    }

    fun plain(src: String) = md(src).toString()

    /** WhatsApp-style list time: "14:05" today, "Yesterday", else "17/12/26". */
    fun shortTime(rfc3339: String): String {
        val t = runCatching { OffsetDateTime.parse(rfc3339).atZoneSameInstant(ZoneId.systemDefault()) }.getOrNull() ?: return ""
        val today = LocalDate.now()
        return when (t.toLocalDate()) {
            today -> t.format(DateTimeFormatter.ofPattern("HH:mm"))
            today.minusDays(1) -> "Yesterday"
            else -> t.format(DateTimeFormatter.ofPattern("dd/MM/yy"))
        }
    }

    /** Date chip label: "Today", "Yesterday", "17 December 2026". */
    fun dayLabel(day: String): String {
        val d = runCatching { LocalDate.parse(day) }.getOrNull() ?: return day
        val today = LocalDate.now()
        return when (d) {
            today -> "Today"
            today.minusDays(1) -> "Yesterday"
            else -> d.format(DateTimeFormatter.ofPattern("d MMMM yyyy"))
        }
    }
}
