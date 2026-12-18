package app.wpass

import android.content.Context
import android.content.res.Configuration
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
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
 * WhatsApp's design language (green accents, chat rows, wallpaper, bubbles),
 * with wpass's own name and icon. Light and dark follow the system.
 */
object Ui {
    class Pal(
        val bg: Int, val bar: Int, val title: Int, val text: Int, val sub: Int, val divider: Int,
        val green: Int, val badge: Int, val badgeText: Int, val wallpaper: Int,
        val bubbleIn: Int, val bubbleOut: Int, val chip: Int, val chipOn: Int, val chipOnText: Int,
        val field: Int, val dateChip: Int, val dark: Boolean,
    )

    private val LIGHT = Pal(
        bg = 0xFFFFFFFF.toInt(), bar = 0xFFFFFFFF.toInt(), title = 0xFF1DAA61.toInt(), text = 0xFF111B21.toInt(),
        sub = 0xFF667781.toInt(), divider = 0xFFE9EDEF.toInt(), green = 0xFF00A884.toInt(),
        badge = 0xFF25D366.toInt(), badgeText = 0xFFFFFFFF.toInt(), wallpaper = 0xFFEFEAE2.toInt(),
        bubbleIn = 0xFFFFFFFF.toInt(), bubbleOut = 0xFFD9FDD3.toInt(), chip = 0xFFF0F2F5.toInt(),
        chipOn = 0xFFD8FDD2.toInt(), chipOnText = 0xFF15603E.toInt(), field = 0xFFF0F2F5.toInt(),
        dateChip = 0xFFFFFFFF.toInt(), dark = false,
    )
    private val DARK = Pal(
        bg = 0xFF0B141A.toInt(), bar = 0xFF0B141A.toInt(), title = 0xFFFFFFFF.toInt(), text = 0xFFE9EDEF.toInt(),
        sub = 0xFF8696A0.toInt(), divider = 0xFF222D34.toInt(), green = 0xFF00A884.toInt(),
        badge = 0xFF21C063.toInt(), badgeText = 0xFF111B21.toInt(), wallpaper = 0xFF0B141A.toInt(),
        bubbleIn = 0xFF202C33.toInt(), bubbleOut = 0xFF005C4B.toInt(), chip = 0xFF202C33.toInt(),
        chipOn = 0xFF103529.toInt(), chipOnText = 0xFFD8FDD2.toInt(), field = 0xFF202C33.toInt(),
        dateChip = 0xFF182229.toInt(), dark = true,
    )

    lateinit var p: Pal
    private var density = 1f

    fun init(ctx: Context) {
        val night = ctx.resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK
        p = if (night == Configuration.UI_MODE_NIGHT_YES) DARK else LIGHT
        density = ctx.resources.displayMetrics.density
    }

    fun dp(v: Int) = (v * density).toInt()

    fun round(color: Int, radiusDp: Int) = GradientDrawable().apply {
        setColor(color)
        cornerRadius = dp(radiusDp).toFloat()
    }

    /** Bubble with WhatsApp's flat corner on the sender's side. */
    fun bubble(color: Int, outgoing: Boolean) = GradientDrawable().apply {
        setColor(color)
        val r = dp(8).toFloat()
        cornerRadii = if (outgoing) floatArrayOf(r, r, 0f, 0f, r, r, r, r) else floatArrayOf(0f, 0f, r, r, r, r, r, r)
    }

    fun text(ctx: Context, s: CharSequence = "", sp: Float = 16f, color: Int = p.text, bold: Boolean = false) =
        TextView(ctx).apply {
            text = s
            setTextSize(TypedValue.COMPLEX_UNIT_SP, sp)
            setTextColor(color)
            if (bold) typeface = Typeface.create("sans-serif-medium", Typeface.NORMAL)
        }

    private val avatarColors = intArrayOf(
        0xFF25D366.toInt(), 0xFF53BDEB.toInt(), 0xFFFFBC38.toInt(), 0xFFFF6B6B.toInt(),
        0xFFA78BFA.toInt(), 0xFF02A698.toInt(), 0xFFE26EAD.toInt(),
    )

    /** A chat's colour: avatar background and its name label in summaries. */
    fun colorFor(name: String) = avatarColors[Math.floorMod(name.hashCode(), avatarColors.size)]

    /** Round avatar with the chat's initial; colour fixed per name. */
    fun avatar(ctx: Context, name: String, sizeDp: Int = 48) = TextView(ctx).apply {
        text = name.trim().firstOrNull { it.isLetterOrDigit() }?.uppercase() ?: name.trim().take(1).ifEmpty { "#" }
        gravity = Gravity.CENTER
        setTextColor(0xFFFFFFFF.toInt())
        setTextSize(TypedValue.COMPLEX_UNIT_SP, sizeDp / 2.4f)
        typeface = Typeface.create("sans-serif-medium", Typeface.NORMAL)
        background = GradientDrawable().apply {
            shape = GradientDrawable.OVAL
            setColor(colorFor(name))
        }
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
