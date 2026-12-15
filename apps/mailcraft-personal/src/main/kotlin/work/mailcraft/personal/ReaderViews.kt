// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0

package work.mailcraft.personal

import androidx.compose.animation.*
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.tween
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.interaction.collectIsPressedAsState
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.sizeIn
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.Typography
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.key
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import java.util.Calendar

@Immutable
private data class ReaderPalette(
    val bgPaper: Color,
    val bgSurface: Color,
    val bgSurfaceSubtle: Color,
    val bgActiveTint: Color,
    val bgChip: Color,
    val inkPrimary: Color,
    val inkSecondary: Color,
    val inkMuted: Color,
    val borderHairline: Color,
    val borderStrong: Color,
    val borderRail: Color,
    val accent: Color,
    val accentOn: Color,
    // Amber reserved strictly for urgent deadlines
    val urgentFg: Color,
    val urgentDot: Color,
    val urgentBg: Color,
    val urgentBorder: Color,
)

private val CoolPaperLight = ReaderPalette(
    bgPaper = Color(0xFFF4F7FA),
    bgSurface = Color(0xFFFFFFFF),
    bgSurfaceSubtle = Color(0xFFEAF0F6),
    bgActiveTint = Color(0xFFDCEBFF),
    bgChip = Color(0xFFE8EEF5),
    inkPrimary = Color(0xFF132030),
    inkSecondary = Color(0xFF415368),
    inkMuted = Color(0xFF53667C),
    borderHairline = Color(0xFFD6E0EB),
    borderStrong = Color(0xFFBCCBE0),
    borderRail = Color(0xFFC3D2E2),
    accent = Color(0xFF185AC6),
    accentOn = Color(0xFFFFFFFF),
    urgentFg = Color(0xFF944A00),
    urgentDot = Color(0xFFD97706),
    urgentBg = Color(0xFFFEF3DC),
    urgentBorder = Color(0xFFE8BD6B),
)

private val BlueSlateDark = ReaderPalette(
    bgPaper = Color(0xFF101720),
    bgSurface = Color(0xFF16202C),
    bgSurfaceSubtle = Color(0xFF1B2736),
    bgActiveTint = Color(0xFF19365E),
    bgChip = Color(0xFF1E2C3C),
    inkPrimary = Color(0xFFE9F0F8),
    inkSecondary = Color(0xFFA9BBD0),
    inkMuted = Color(0xFF869AB1),
    borderHairline = Color(0xFF233244),
    borderStrong = Color(0xFF32465E),
    borderRail = Color(0xFF2C4058),
    accent = Color(0xFF63A1FF),
    accentOn = Color(0xFF081529),
    urgentFg = Color(0xFFF6B44B),
    urgentDot = Color(0xFFF59E0B),
    urgentBg = Color(0xFF2D2111),
    urgentBorder = Color(0xFF7A5318),
)

private val ReaderTypography = Typography(
    titleMedium = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.SemiBold,
        fontSize = 17.sp,
        lineHeight = 22.sp,
        letterSpacing = (-0.2).sp,
    ),
    titleSmall = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.SemiBold,
        fontSize = 14.sp,
        lineHeight = 19.sp,
    ),
    bodyMedium = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.Normal,
        fontSize = 14.sp,
        lineHeight = 20.sp,
    ),
    bodySmall = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.Normal,
        fontSize = 12.5.sp,
        lineHeight = 17.sp,
    ),
    labelMedium = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.SemiBold,
        fontSize = 11.5.sp,
        lineHeight = 15.sp,
    ),
    labelSmall = TextStyle(
        fontFamily = FontFamily.SansSerif,
        fontWeight = FontWeight.Bold,
        fontSize = 10.5.sp,
        lineHeight = 14.sp,
        letterSpacing = 0.5.sp,
    ),
)

private val ScheduleRailWidth = 68.dp
private val SampleSearchQueries = listOf("code", "invoice", "clinic", "receipt", "travel", "meeting")
private val MonthShortNames = listOf(
    "Jan", "Feb", "Mar", "Apr", "May", "Jun",
    "Jul", "Aug", "Sep", "Oct", "Nov", "Dec",
)

private enum class LineGlyph {
    Inbox,
    Key,
    Search,
    Folder,
    Bell,
    Lock,
    SystemTheme,
    Sun,
    Moon,
    Refresh,
    Back,
    Copy,
    Clock,
    Shield,
    ChevronRight,
    Close,
}

private enum class DeadlineUrgency {
    None,
    Scheduled,
    Urgent,
}

private data class RailTiming(
    val primaryLabel: String,
    val secondaryLabel: String,
    val urgency: DeadlineUrgency,
    val detailBannerText: String,
)

private fun Appearance.glyph() = when (this) {
    Appearance.System -> LineGlyph.SystemTheme
    Appearance.Light -> LineGlyph.Sun
    Appearance.Dark -> LineGlyph.Moon
}

@Composable
internal fun AppearanceButton(onClick: () -> Unit) {
    val mode = LocalAppearance.current
    AccessibleIconAction(
        glyph = mode.glyph(),
        contentDescription = mode.description(),
        tint = MaterialTheme.colorScheme.onSurfaceVariant,
        onClick = onClick,
    )
}

private fun paletteFor(dark: Boolean) = if (dark) BlueSlateDark else CoolPaperLight

@Composable
internal fun ReaderTheme(mode: Appearance, content: @Composable () -> Unit) {
    val dark = mode.isDark()
    val palette = paletteFor(dark)
    val colors = if (dark) darkColorScheme() else lightColorScheme()
    val scheme = colors.copy(
        primary = palette.accent,
        onPrimary = palette.accentOn,
        primaryContainer = palette.bgActiveTint,
        onPrimaryContainer = palette.accent,
        background = palette.bgPaper,
        onBackground = palette.inkPrimary,
        surface = palette.bgSurface,
        onSurface = palette.inkPrimary,
        surfaceVariant = palette.bgSurfaceSubtle,
        onSurfaceVariant = palette.inkSecondary,
        outline = palette.borderRail,
        outlineVariant = palette.borderHairline,
    )
    androidx.compose.runtime.CompositionLocalProvider(LocalAppearance provides mode) {
        MaterialTheme(colorScheme = scheme, typography = ReaderTypography, content = content)
    }
}

@Composable
fun ReaderViews(
    state: ReaderState,
    action: (String, String) -> Unit,
) {
    val palette = paletteFor(LocalAppearance.current.isDark())
    val nowSeconds = System.currentTimeMillis() / 1000L
    val today = currentCalendarDay(nowSeconds)
    val isDetail = state.screen == "detail"
    val positions = remember { ListPositions() }
    var lastTab by remember { mutableStateOf(state.screen) }
    if (!isDetail) SideEffect { lastTab = state.screen }

    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(palette.bgPaper),
        contentAlignment = Alignment.TopCenter,
    ) {
        Column(
            modifier = Modifier
                .fillMaxSize()
                .widthIn(max = 560.dp)
                .background(palette.bgPaper),
        ) {
            ReaderTopBar(
                state = state,
                palette = palette,
                action = action,
            )

            AnimatedContent(
                targetState = state.notice,
                transitionSpec = {
                    (fadeIn(tween(135)) + expandVertically(tween(160), expandFrom = Alignment.Top)) togetherWith
                        (fadeOut(tween(85)) + shrinkVertically(tween(120), shrinkTowards = Alignment.Top))
                },
                label = "Reader notice",
            ) { notice ->
                if (notice.isNotBlank()) Column { NoticeBanner(notice, palette) }
            }

            CompositionLocalProvider(LocalListPositions provides positions) {
                ReaderPages(state, action, Modifier.weight(1f).fillMaxWidth()) { page, dispatch ->
                    when (page.screen) {
                        "detail" -> DetailContent(
                            detail = page.detail,
                            palette = palette,
                            nowSeconds = nowSeconds,
                            today = today,
                            action = dispatch,
                        )
                        "codes" -> CodesContent(
                            state = page,
                            palette = palette,
                            nowSeconds = nowSeconds,
                            action = dispatch,
                        )
                        "search" -> SearchContent(
                            state = page,
                            palette = palette,
                            nowSeconds = nowSeconds,
                            today = today,
                            action = dispatch,
                        )
                        "folders" -> FoldersContent(
                            state = page,
                            palette = palette,
                            action = dispatch,
                        )
                        "folder" -> FolderMessagesContent(
                            state = page,
                            palette = palette,
                            nowSeconds = nowSeconds,
                            today = today,
                            action = dispatch,
                        )
                        else -> InboxListContent(
                            state = page,
                            palette = palette,
                            nowSeconds = nowSeconds,
                            today = today,
                            action = dispatch,
                        )
                    }
                }
            }

            AnimatedVisibility(
                visible = !isDetail,
                enter = expandVertically(tween(190), expandFrom = Alignment.Bottom) + fadeIn(tween(145)),
                exit = shrinkVertically(tween(155), shrinkTowards = Alignment.Bottom) + fadeOut(tween(90)),
            ) {
                ReaderBottomNav(
                    screen = if (isDetail) lastTab else state.screen,
                    palette = palette,
                    action = if (isDetail) { _, _ -> } else action,
                )
            }
        }
    }
}

@Composable
private fun ReaderTopBar(
    state: ReaderState,
    palette: ReaderPalette,
    action: (String, String) -> Unit,
) {
    val showBack = state.screen == "detail" || state.screen == "folder"
    val title = when (state.screen) {
        "detail" -> state.detail?.folder?.ifBlank { "Inbox" } ?: "Message"
        "folder" -> state.folder.ifBlank { "Folder" }
        "codes" -> "Verification Codes"
        "search" -> "Search"
        "folders" -> "Folders"
        "unread" -> "MailCraft++"
        "important" -> "MailCraft++"
        else -> "MailCraft++"
    }
    val subtitle = when {
        state.busy -> "Updating…"
        state.screen == "detail" -> {
            val row = state.detail
            when {
                row == null -> "Unavailable"
                row.read -> "Read"
                else -> "Unread · Peek"
            }
        }
        state.screen == "folder" -> "${state.rows.size} messages"
        state.screen == "codes" -> {
            val codeCount = state.rows.count { it.code.isNotBlank() }
            if (codeCount == 1) "1 recent code" else "$codeCount recent codes"
        }
        state.screen == "search" -> if (state.query.isBlank()) "Mail, deadlines & codes" else "${state.rows.size} results"
        state.screen == "folders" -> "${state.folders.size} folders"
        state.screen == "unread" -> "${state.rows.size} unread"
        state.screen == "important" -> "${state.rows.size} important"
        else -> "${state.rows.size} in Inbox"
    }

    Surface(
        color = palette.bgPaper,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(modifier = Modifier.statusBarsPadding()) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .height(56.dp)
                    .padding(start = if (showBack) 4.dp else 14.dp, end = 6.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                AnimatedVisibility(
                    visible = showBack,
                    enter = expandHorizontally(tween(180), expandFrom = Alignment.Start) + fadeIn(tween(140)),
                    exit = shrinkHorizontally(tween(150), shrinkTowards = Alignment.Start) + fadeOut(tween(85)),
                ) {
                    AccessibleIconAction(
                        glyph = LineGlyph.Back,
                        contentDescription = "Back",
                        tint = palette.inkPrimary,
                        onClick = { if (showBack) action("back", "") },
                    )
                }

                Column(
                    modifier = Modifier
                        .weight(1f)
                        .padding(end = 6.dp),
                ) {
                    AnimatedContent(
                        targetState = title,
                        transitionSpec = {
                            (fadeIn(tween(115, 65)) + slideInVertically(tween(115, 65)) { it / 3 }) togetherWith
                                (fadeOut(tween(65)) + slideOutVertically(tween(65)) { -it / 4 })
                        },
                        label = "Reader title",
                    ) { heading ->
                        Text(
                            text = heading,
                            style = MaterialTheme.typography.titleMedium,
                            color = palette.inkPrimary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    Text(
                        text = subtitle,
                        style = MaterialTheme.typography.bodySmall.copy(
                            fontSize = 11.5.sp,
                            fontFeatureSettings = "tnum",
                        ),
                        color = palette.inkMuted,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }

                AccessibleIconAction(
                    glyph = LineGlyph.Bell,
                    contentDescription = if (state.alerts) "Mail alerts on" else "Mail alerts off",
                    tint = if (state.alerts) palette.accent else palette.inkMuted,
                    onClick = { action("alerts", "") },
                )

                LockPillButton(
                    enabled = state.lockEnabled,
                    palette = palette,
                    onClick = { action("lock", "") },
                )

                AppearanceButton { action("theme", "") }

                if (state.screen != "detail") {
                    AccessibleIconAction(
                        glyph = LineGlyph.Refresh,
                        contentDescription = "Refresh",
                        tint = if (state.busy) palette.inkMuted else palette.inkSecondary,
                        enabled = !state.busy,
                        onClick = { action("refresh", "") },
                    )
                }
            }

            if (state.busy) {
                LinearProgressIndicator(
                    modifier = Modifier
                        .fillMaxWidth()
                        .height(2.dp),
                    color = palette.accent,
                    trackColor = palette.borderHairline,
                )
            } else {
                HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)
            }
        }
    }
}

@Composable
private fun LockPillButton(
    enabled: Boolean,
    palette: ReaderPalette,
    onClick: () -> Unit,
) {
    Box(
        modifier = Modifier
            .sizeIn(minHeight = 48.dp)
            .clickable(
                role = Role.Button,
                onClickLabel = "App lock settings",
                onClick = onClick,
            )
            .padding(horizontal = 2.dp, vertical = 6.dp),
        contentAlignment = Alignment.Center,
    ) {
        Row(
            modifier = Modifier
                .height(34.dp)
                .clip(RoundedCornerShape(999.dp))
                .background(palette.bgSurface)
                .border(1.dp, palette.borderStrong, RoundedCornerShape(999.dp))
                .padding(horizontal = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(5.dp),
        ) {
            GlyphIcon(
                glyph = LineGlyph.Lock,
                tint = palette.inkSecondary,
                size = 15.dp,
            )
            Text(
                text = if (enabled) "Lock on" else "Lock off",
                style = MaterialTheme.typography.labelMedium,
                color = palette.inkSecondary,
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun NoticeBanner(
    notice: String,
    palette: ReaderPalette,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .background(palette.bgActiveTint)
            .padding(horizontal = 14.dp, vertical = 9.dp)
            .semantics { liveRegion = LiveRegionMode.Polite },
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(
            text = notice,
            style = MaterialTheme.typography.bodySmall.copy(fontWeight = FontWeight.Medium),
            color = palette.inkPrimary,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
    }
    HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)
}

@Composable
private fun InboxListContent(
    state: ReaderState,
    palette: ReaderPalette,
    nowSeconds: Long,
    today: CalendarDay,
    action: (String, String) -> Unit,
) {
    val activeFilter = when (state.screen) {
        "unread" -> "unread"
        "important" -> "important"
        else -> "inbox"
    }

    Column(modifier = Modifier.fillMaxSize()) {
        FilterSegmentedStrip(
            activeFilter = activeFilter,
            palette = palette,
            action = action,
        )

        ReaderPages(state, action, Modifier.weight(1f).fillMaxWidth(), filters = true) { page, dispatch ->
            InboxRows(page, palette, nowSeconds, today, dispatch)
        }
    }
}

@Composable
private fun InboxRows(
    state: ReaderState,
    palette: ReaderPalette,
    nowSeconds: Long,
    today: CalendarDay,
    action: (String, String) -> Unit,
) {
    if (state.busy && state.rows.isEmpty()) {
        PendingRows()
        return
    }
    val activeFilter = state.screen
    val recentCodes = if (activeFilter == "inbox") {
        state.rows.filter { it.code.isNotBlank() && nowSeconds-it.date in -300L..3600L }.take(2)
    } else {
        emptyList()
    }

    val urgentRows = state.rows.filter {
        computeRailTiming(it, today).urgency == DeadlineUrgency.Urgent
    }
    val priorityRows = state.rows.filter { row ->
        val urgency = computeRailTiming(row, today).urgency
        urgency == DeadlineUrgency.Scheduled || (urgency == DeadlineUrgency.None && row.important)
    }
    val calmRows = state.rows.filter { row ->
        val urgency = computeRailTiming(row, today).urgency
        urgency == DeadlineUrgency.None && !row.important
    }

    LazyColumn(
        state = rememberReaderList(state),
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(bottom = 16.dp),
    ) {
        if (recentCodes.isNotEmpty()) {
            item(key = "recent_codes_band") {
                RecentCodesBand(
                    rows = recentCodes,
                    totalCodes = state.rows.count { it.code.isNotBlank() && nowSeconds-it.date in -300L..3600L },
                    palette = palette,
                    nowSeconds = nowSeconds,
                    showSeeAll = true,
                    title = "RECENT CODES",
                    action = action,
                )
            }
        }

        if (state.rows.isEmpty()) {
            item(key = "inbox_empty") {
                EmptyListState(
                    title = when (activeFilter) {
                        "unread" -> "No unread messages"
                        "important" -> "No important messages"
                        else -> "Inbox is clear"
                    },
                    subtitle = "Tap refresh to check for new mail.",
                    palette = palette,
                    actionLabel = if (!state.busy) "Refresh" else null,
                    onAction = { action("refresh", "") },
                )
            }
        } else {
            if (urgentRows.isNotEmpty()) {
                item(key = "sec_urgent") {
                    RailSectionHeader(
                        railLabel = "DUE",
                        title = "URGENT DEADLINES",
                        count = urgentRows.size,
                        isUrgent = true,
                        palette = palette,
                    )
                }
                itemsIndexed(items = urgentRows, key = { idx, row -> "u_${idx}_${row.id}" }) { _, row ->
                    ScheduleRailMailRow(
                        row = row,
                        timing = computeRailTiming(row, today),
                        palette = palette,
                        onOpen = { action("open", row.id) },
                    )
                }
            }

            if (priorityRows.isNotEmpty()) {
                item(key = "sec_priority") {
                    RailSectionHeader(
                        railLabel = "TIME",
                        title = "IMPORTANT & SCHEDULED",
                        count = priorityRows.size,
                        isUrgent = false,
                        palette = palette,
                    )
                }
                itemsIndexed(items = priorityRows, key = { idx, row -> "p_${idx}_${row.id}" }) { _, row ->
                    ScheduleRailMailRow(
                        row = row,
                        timing = computeRailTiming(row, today),
                        palette = palette,
                        onOpen = { action("open", row.id) },
                    )
                }
            }

            if (calmRows.isNotEmpty()) {
                item(key = "sec_calm") {
                    RailSectionHeader(
                        railLabel = "RECV",
                        title = if (urgentRows.isEmpty() && priorityRows.isEmpty()) "MESSAGES" else "EARLIER",
                        count = calmRows.size,
                        isUrgent = false,
                        palette = palette,
                    )
                }
                itemsIndexed(items = calmRows, key = { idx, row -> "c_${idx}_${row.id}" }) { _, row ->
                    ScheduleRailMailRow(
                        row = row,
                        timing = computeRailTiming(row, today),
                        palette = palette,
                        onOpen = { action("open", row.id) },
                    )
                }
            }
        }

        if (state.more) {
            item(key = "inbox_load_more") {
                LoadMoreFooter(
                    busy = state.busy,
                    palette = palette,
                    onClick = { action("more", "") },
                )
            }
        }
    }
}

@Composable
private fun FilterSegmentedStrip(
    activeFilter: String,
    palette: ReaderPalette,
    action: (String, String) -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .background(palette.bgPaper)
            .padding(start = 12.dp, end = 6.dp, top = 6.dp, bottom = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.SpaceBetween,
    ) {
        Row(
            modifier = Modifier
                .weight(1f, fill = false)
                .horizontalScroll(rememberScrollState())
                .clip(RoundedCornerShape(999.dp))
                .background(palette.bgSurfaceSubtle)
                .border(1.dp, palette.borderHairline, RoundedCornerShape(999.dp))
                .padding(2.dp),
            horizontalArrangement = Arrangement.spacedBy(2.dp),
        ) {
            FilterSegmentPill(
                label = "All",
                selected = activeFilter == "inbox",
                palette = palette,
                onClick = { action("tab", "inbox") },
            )
            FilterSegmentPill(
                label = "Unread",
                selected = activeFilter == "unread",
                palette = palette,
                onClick = { action("tab", "unread") },
            )
            FilterSegmentPill(
                label = "Important",
                selected = activeFilter == "important",
                palette = palette,
                onClick = { action("tab", "important") },
            )
        }

        AccessibleIconAction(
            glyph = LineGlyph.Search,
            contentDescription = "Search mail and codes",
            tint = palette.inkSecondary,
            onClick = { action("tab", "search") },
        )
    }
    HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)
}

@Composable
private fun FilterSegmentPill(
    label: String,
    selected: Boolean,
    palette: ReaderPalette,
    onClick: () -> Unit,
) {
    val fill by animateColorAsState(
        if (selected) palette.accent else palette.bgSurfaceSubtle, tween(145), label = "Filter background"
    )
    val ink by animateColorAsState(
        if (selected) palette.accentOn else palette.inkSecondary, tween(145), label = "Filter text"
    )
    Box(
        modifier = Modifier
            .sizeIn(minHeight = 36.dp)
            .clip(RoundedCornerShape(999.dp))
            .background(fill)
            .clickable(role = Role.Tab, onClick = onClick)
            .semantics { this.selected = selected }
            .padding(horizontal = 13.dp, vertical = 8.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelMedium.copy(
                fontSize = 12.5.sp,
                fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Medium,
            ),
            color = ink,
            maxLines = 1,
        )
    }
}

@Composable
private fun RecentCodesBand(
    rows: List<MailRow>,
    totalCodes: Int,
    palette: ReaderPalette,
    nowSeconds: Long,
    showSeeAll: Boolean,
    title: String,
    action: (String, String) -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .background(palette.bgSurfaceSubtle)
            .padding(horizontal = 12.dp, vertical = 8.dp),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(bottom = 5.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(5.dp),
            ) {
                GlyphIcon(glyph = LineGlyph.Key, tint = palette.inkMuted, size = 14.dp)
                Text(
                    text = title,
                    style = MaterialTheme.typography.labelSmall,
                    color = palette.inkMuted,
                    modifier = Modifier.semantics { heading() },
                )
            }
            if (showSeeAll) {
                Text(
                    text = "All $totalCodes ›",
                    style = MaterialTheme.typography.labelMedium.copy(fontFeatureSettings = "tnum"),
                    color = palette.accent,
                    modifier = Modifier
                        .clip(RoundedCornerShape(6.dp))
                        .clickable(role = Role.Button) { action("tab", "codes") }
                        .padding(horizontal = 6.dp, vertical = 4.dp),
                )
            }
        }

        Column(
            modifier = Modifier
                .fillMaxWidth()
                .clip(RoundedCornerShape(10.dp))
                .background(palette.bgSurface)
                .border(1.dp, palette.borderHairline, RoundedCornerShape(10.dp)),
        ) {
            rows.forEachIndexed { idx, row ->
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .sizeIn(minHeight = 48.dp)
                        .padding(start = 10.dp, end = 6.dp, top = 4.dp, bottom = 4.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Column(
                        modifier = Modifier
                            .weight(1f)
                            .clip(RoundedCornerShape(6.dp))
                            .clickable(role = Role.Button) { action("open", row.id) }
                            .padding(vertical = 4.dp),
                    ) {
                        Text(
                            text = row.sender.ifBlank { row.email },
                            style = MaterialTheme.typography.labelMedium.copy(fontSize = 12.5.sp),
                            color = palette.inkPrimary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        Text(
                            text = formatAge(row.date, nowSeconds),
                            style = MaterialTheme.typography.bodySmall.copy(
                                fontSize = 11.sp,
                                fontFeatureSettings = "tnum",
                            ),
                            color = palette.inkMuted,
                            maxLines = 1,
                        )
                    }

                    Text(
                        text = formatCodeForDisplay(row.code),
                        style = TextStyle(
                            fontFamily = FontFamily.Monospace,
                            fontWeight = FontWeight.Bold,
                            fontSize = 15.5.sp,
                            letterSpacing = 1.sp,
                            fontFeatureSettings = "tnum",
                        ),
                        color = palette.accent,
                        maxLines = 1,
                    )

                    CopyCodePill(
                        sender = row.sender,
                        palette = palette,
                        onCopy = { action("copy", row.code) },
                    )
                }

                if (idx < rows.lastIndex) {
                    HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)
                }
            }
        }
    }
    HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)
}

@Composable
private fun CopyCodePill(
    sender: String,
    palette: ReaderPalette,
    onCopy: () -> Unit,
) {
    val labelTarget = sender.ifBlank { "message" }
    Box(
        modifier = Modifier
            .sizeIn(minWidth = 68.dp, minHeight = 44.dp)
            .clickable(
                role = Role.Button,
                onClickLabel = "Copy verification code for $labelTarget",
                onClick = onCopy,
            )
            .clearAndSetSemantics {
                role = Role.Button
                contentDescription = "Copy verification code for $labelTarget"
            },
        contentAlignment = Alignment.Center,
    ) {
        Row(
            modifier = Modifier
                .height(34.dp)
                .clip(RoundedCornerShape(999.dp))
                .background(palette.bgActiveTint)
                .padding(horizontal = 11.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(5.dp),
        ) {
            GlyphIcon(glyph = LineGlyph.Copy, tint = palette.accent, size = 14.dp)
            Text(
                text = "Copy",
                style = MaterialTheme.typography.labelMedium,
                color = palette.accent,
                maxLines = 1,
            )
        }
    }
}

@Composable
private fun RailSectionHeader(
    railLabel: String,
    title: String,
    count: Int,
    isUrgent: Boolean,
    palette: ReaderPalette,
) {
    val stackRail = LocalDensity.current.fontScale >= 1.3f

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .height(IntrinsicSize.Min)
            .background(palette.bgPaper)
            .semantics { heading() },
        verticalAlignment = Alignment.CenterVertically,
    ) {
        if (!stackRail) {
            Box(
                modifier = Modifier
                    .width(ScheduleRailWidth)
                    .fillMaxHeight()
                    .padding(end = 9.dp, top = 5.dp, bottom = 5.dp),
                contentAlignment = Alignment.CenterEnd,
            ) {
                Text(
                    text = railLabel,
                    style = MaterialTheme.typography.labelSmall.copy(fontSize = 9.5.sp),
                    color = palette.inkMuted,
                    maxLines = 1,
                )
            }
            Box(
                modifier = Modifier
                    .width(1.dp)
                    .fillMaxHeight()
                    .background(palette.borderRail),
            )
        }

        Row(
            modifier = Modifier
                .weight(1f)
                .padding(horizontal = 12.dp, vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Text(
                text = title,
                style = MaterialTheme.typography.labelSmall,
                color = if (isUrgent) palette.urgentFg else palette.inkMuted,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                text = count.toString(),
                style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum"),
                color = if (isUrgent) palette.urgentFg else palette.inkMuted,
            )
        }
    }
    HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)
}

@Composable
private fun ScheduleRailMailRow(
    row: MailRow,
    timing: RailTiming,
    palette: ReaderPalette,
    onOpen: () -> Unit,
) {
    val isUrgent = timing.urgency == DeadlineUrgency.Urgent
    val isScheduled = timing.urgency == DeadlineUrgency.Scheduled
    val stackRail = LocalDensity.current.fontScale >= 1.3f

    val rowBackground = when {
        isUrgent -> palette.bgSurface
        !row.read -> palette.bgSurface
        else -> palette.bgPaper
    }
    val railBackground = if (isUrgent) palette.urgentBg else palette.bgSurfaceSubtle.copy(alpha = 0.55f)
    val spineColor = if (isUrgent) palette.urgentDot else palette.borderRail
    val spineWidth = if (isUrgent) 2.dp else 1.dp

    val timeColor = when {
        isUrgent -> palette.urgentFg
        isScheduled -> palette.accent
        else -> palette.inkMuted
    }
    val timeWeight = if (isUrgent || isScheduled) FontWeight.Bold else FontWeight.Medium

    val previewText = when {
        row.preview.isNotBlank() -> row.preview
        row.summary.isNotBlank() -> row.summary
        else -> row.body.lineSequence().firstOrNull().orEmpty()
    }
    val primaryTag = row.categories.firstOrNull { it.isNotBlank() }.orEmpty()

    val spokenSummary = buildString {
        if (isUrgent) append("Urgent deadline ${timing.primaryLabel}. ")
        else if (isScheduled) append("Scheduled ${timing.primaryLabel}. ")
        else append("Received ${timing.primaryLabel}. ")
        if (!row.read) append("Unread. ")
        if (row.important) append("Important. ")
        append(row.sender.ifBlank { row.email })
        append(". ")
        append(row.subject.ifBlank { "No subject" })
    }

    val touch = remember { MutableInteractionSource() }
    val pressed by touch.collectIsPressedAsState()
    val scale by animateFloatAsState(if (pressed) .984f else 1f, tween(if (pressed) 75 else 135), label = "Mail press")
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .graphicsLayer { scaleX = scale; scaleY = scale }
            .background(rowBackground)
            .clickable(interactionSource = touch, indication = androidx.compose.foundation.LocalIndication.current,
                role = Role.Button, onClick = onOpen)
            .semantics(mergeDescendants = true) {
                contentDescription = spokenSummary
            },
    ) {
        if (stackRail) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalArrangement = Arrangement.spacedBy(4.dp),
            ) {
                Row(
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    RailStatusDot(
                        isUrgent = isUrgent,
                        isScheduled = isScheduled,
                        isUnread = !row.read,
                        palette = palette,
                    )
                    Text(
                        text = buildString {
                            append(timing.primaryLabel)
                            if (timing.secondaryLabel.isNotBlank()) {
                                append(" · ")
                                append(timing.secondaryLabel)
                            }
                        },
                        style = MaterialTheme.typography.labelMedium.copy(
                            fontWeight = timeWeight,
                            fontFeatureSettings = "tnum",
                        ),
                        color = timeColor,
                    )
                }
                RowMessageBody(
                    row = row,
                    previewText = previewText,
                    primaryTag = primaryTag,
                    palette = palette,
                )
            }
        } else {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .height(IntrinsicSize.Min),
            ) {
                Box(
                    modifier = Modifier
                        .width(ScheduleRailWidth)
                        .fillMaxHeight()
                        .background(railBackground)
                        .padding(start = 6.dp, end = 10.dp, top = 11.dp, bottom = 11.dp),
                ) {
                    Column(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalAlignment = Alignment.End,
                    ) {
                        Text(
                            text = timing.primaryLabel,
                            style = MaterialTheme.typography.labelMedium.copy(
                                fontSize = 11.5.sp,
                                fontWeight = timeWeight,
                                fontFeatureSettings = "tnum",
                            ),
                            color = timeColor,
                            maxLines = 1,
                            textAlign = TextAlign.End,
                        )
                        if (timing.secondaryLabel.isNotBlank()) {
                            Text(
                                text = timing.secondaryLabel,
                                style = MaterialTheme.typography.labelSmall.copy(
                                    fontSize = 9.5.sp,
                                    letterSpacing = 0.2.sp,
                                ),
                                color = timeColor,
                                maxLines = 1,
                                textAlign = TextAlign.End,
                            )
                        }
                    }
                }

                Box(
                    modifier = Modifier
                        .width(spineWidth)
                        .fillMaxHeight()
                        .background(spineColor),
                    contentAlignment = Alignment.TopCenter,
                ) {
                    Box(modifier = Modifier.padding(top = 14.dp)) {
                        RailStatusDot(
                            isUrgent = isUrgent,
                            isScheduled = isScheduled,
                            isUnread = !row.read,
                            palette = palette,
                        )
                    }
                }

                Column(
                    modifier = Modifier
                        .weight(1f)
                        .padding(horizontal = 12.dp, vertical = 10.dp),
                ) {
                    RowMessageBody(
                        row = row,
                        previewText = previewText,
                        primaryTag = primaryTag,
                        palette = palette,
                    )
                }
            }
        }
        HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)
    }
}

@Composable
private fun RailStatusDot(
    isUrgent: Boolean,
    isScheduled: Boolean,
    isUnread: Boolean,
    palette: ReaderPalette,
) {
    Canvas(modifier = Modifier.size(9.dp)) {
        val center = Offset(size.width / 2f, size.height / 2f)
        when {
            isUrgent -> {
                drawCircle(color = palette.urgentDot, radius = 4.2.dp.toPx(), center = center)
            }
            isScheduled -> {
                drawCircle(color = palette.bgSurface, radius = 3.6.dp.toPx(), center = center)
                drawCircle(
                    color = palette.accent,
                    radius = 3.6.dp.toPx(),
                    center = center,
                    style = Stroke(width = 1.8.dp.toPx()),
                )
            }
            isUnread -> {
                drawCircle(color = palette.accent, radius = 3.2.dp.toPx(), center = center)
            }
            else -> {
                drawCircle(color = palette.borderRail.copy(alpha = 0.65f), radius = 2.4.dp.toPx(), center = center)
            }
        }
    }
}

@Composable
private fun RowMessageBody(
    row: MailRow,
    previewText: String,
    primaryTag: String,
    palette: ReaderPalette,
) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        Text(
            text = row.sender.ifBlank { row.email.ifBlank { "Unknown sender" } },
            style = MaterialTheme.typography.titleSmall.copy(
                fontSize = 13.5.sp,
                fontWeight = if (!row.read) FontWeight.Bold else FontWeight.Medium,
            ),
            color = if (!row.read) palette.inkPrimary else palette.inkSecondary,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f),
        )

        if (row.code.isNotBlank()) {
            InlineTagPill(
                label = "Code",
                highlighted = true,
                palette = palette,
            )
        } else if (row.important) {
            InlineTagPill(
                label = primaryTag.ifBlank { "Important" },
                highlighted = true,
                palette = palette,
            )
        } else if (primaryTag.isNotBlank()) {
            InlineTagPill(
                label = primaryTag,
                highlighted = false,
                palette = palette,
            )
        }
    }

    Spacer(modifier = Modifier.height(2.dp))

    Text(
        text = row.subject.ifBlank { "(No subject)" },
        style = MaterialTheme.typography.bodyMedium.copy(
            fontSize = 13.5.sp,
            lineHeight = 18.sp,
            fontWeight = if (!row.read) FontWeight.SemiBold else FontWeight.Normal,
        ),
        color = palette.inkPrimary,
        maxLines = 1,
        overflow = TextOverflow.Ellipsis,
    )

    if (previewText.isNotBlank()) {
        Spacer(modifier = Modifier.height(2.dp))
        Text(
            text = previewText,
            style = MaterialTheme.typography.bodySmall.copy(fontSize = 12.25.sp),
            color = palette.inkMuted,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun InlineTagPill(
    label: String,
    highlighted: Boolean,
    palette: ReaderPalette,
) {
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(4.dp))
            .background(if (highlighted) palette.bgActiveTint else palette.bgSurfaceSubtle)
            .border(
                width = 1.dp,
                color = if (highlighted) Color.Transparent else palette.borderHairline,
                shape = RoundedCornerShape(4.dp),
            )
            .padding(horizontal = 6.dp, vertical = 1.dp),
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelSmall.copy(
                fontSize = 10.sp,
                fontWeight = FontWeight.SemiBold,
                letterSpacing = 0.sp,
            ),
            color = if (highlighted) palette.accent else palette.inkSecondary,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun CodesContent(
    state: ReaderState,
    palette: ReaderPalette,
    nowSeconds: Long,
    action: (String, String) -> Unit,
) {
    val codeRows = state.rows.filter { it.code.isNotBlank() }

    Column(modifier = Modifier.fillMaxSize()) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .background(palette.bgSurfaceSubtle)
                .padding(horizontal = 12.dp, vertical = 8.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.SpaceBetween,
        ) {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                GlyphIcon(glyph = LineGlyph.Shield, tint = palette.inkMuted, size = 15.dp)
                Text(
                    text = "ON-DEVICE CODES · QUICK COPY",
                    style = MaterialTheme.typography.labelSmall,
                    color = palette.inkMuted,
                )
            }
            if (state.lockEnabled) Text(
                text = "Lock now",
                style = MaterialTheme.typography.labelMedium,
                color = palette.accent,
                modifier = Modifier
                    .clip(RoundedCornerShape(6.dp))
                    .clickable(role = Role.Button) { action("lockNow", "") }
                    .padding(horizontal = 8.dp, vertical = 4.dp),
            )
        }
        HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)

        if (state.busy && codeRows.isEmpty()) {
            PendingRows()
        } else if (codeRows.isEmpty()) {
            EmptyListState(
                title = "No recent verification codes",
                subtitle = "Codes from the last hour appear here for one-tap copy.",
                palette = palette,
                actionLabel = if (state.busy) null else if (state.more) "Check older messages" else "Refresh",
                onAction = { action(if (state.more) "more" else "refresh", "") },
            )
        } else {
            LazyColumn(
                state = rememberReaderList(state),
                modifier = Modifier
                    .weight(1f)
                    .fillMaxWidth(),
                contentPadding = PaddingValues(bottom = 16.dp),
            ) {
                itemsIndexed(items = codeRows, key = { idx, row -> "code_${idx}_${row.id}" }) { _, row ->
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .background(palette.bgSurface)
                            .padding(horizontal = 14.dp, vertical = 13.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.Top,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Column(
                                modifier = Modifier
                                    .weight(1f)
                                    .padding(end = 8.dp),
                            ) {
                                Text(
                                    text = row.sender.ifBlank { row.email },
                                    style = MaterialTheme.typography.titleSmall,
                                    color = palette.inkPrimary,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                Text(
                                    text = row.subject.ifBlank { row.preview },
                                    style = MaterialTheme.typography.bodySmall,
                                    color = palette.inkMuted,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            }

                            Box(
                                modifier = Modifier
                                    .clip(RoundedCornerShape(999.dp))
                                    .background(palette.bgSurfaceSubtle)
                                    .border(1.dp, palette.borderHairline, RoundedCornerShape(999.dp))
                                    .padding(horizontal = 8.dp, vertical = 2.dp),
                            ) {
                                Text(
                                    text = formatAge(row.date, nowSeconds),
                                    style = MaterialTheme.typography.labelMedium.copy(
                                        fontSize = 11.sp,
                                        fontFeatureSettings = "tnum",
                                    ),
                                    color = palette.inkSecondary,
                                    maxLines = 1,
                                )
                            }
                        }

                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.SpaceBetween,
                        ) {
                            Text(
                                text = formatCodeForDisplay(row.code),
                                style = TextStyle(
                                    fontFamily = FontFamily.Monospace,
                                    fontWeight = FontWeight.Bold,
                                    fontSize = 22.sp,
                                    letterSpacing = 2.sp,
                                    fontFeatureSettings = "tnum",
                                ),
                                color = palette.accent,
                                maxLines = 1,
                            )

                            Row(
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(6.dp),
                            ) {
                                TextButton(
                                    onClick = { action("open", row.id) },
                                    contentPadding = PaddingValues(horizontal = 10.dp, vertical = 6.dp),
                                ) {
                                    Text(
                                        text = "Email",
                                        style = MaterialTheme.typography.labelMedium,
                                        color = palette.inkSecondary,
                                    )
                                }
                                CopyCodePill(
                                    sender = row.sender,
                                    palette = palette,
                                    onCopy = { action("copy", row.code) },
                                )
                            }
                        }
                    }
                    HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)
                }

                if (state.more) {
                    item(key = "codes_load_more") {
                        LoadMoreFooter(
                            busy = state.busy,
                            palette = palette,
                            onClick = { action("more", "") },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun SearchContent(
    state: ReaderState,
    palette: ReaderPalette,
    nowSeconds: Long,
    today: CalendarDay,
    action: (String, String) -> Unit,
) {
    val matchingCodes = if (state.query.isNotBlank()) {
        state.rows.filter { it.code.isNotBlank() }.take(3)
    } else {
        emptyList()
    }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .imePadding(),
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .background(palette.bgPaper)
                .padding(horizontal = 12.dp, vertical = 10.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .height(46.dp)
                    .clip(RoundedCornerShape(999.dp))
                    .background(palette.bgSurface)
                    .border(
                        width = 1.dp,
                        color = if (state.query.isNotBlank()) palette.accent else palette.borderStrong,
                        shape = RoundedCornerShape(999.dp),
                    )
                    .padding(start = 14.dp, end = 4.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                GlyphIcon(glyph = LineGlyph.Search, tint = palette.inkMuted, size = 18.dp)

                Box(
                    modifier = Modifier.weight(1f),
                    contentAlignment = Alignment.CenterStart,
                ) {
                    if (state.query.isEmpty()) {
                        Text(
                            text = "Search people, subjects and previews…",
                            style = MaterialTheme.typography.bodyMedium,
                            color = palette.inkMuted,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    BasicTextField(
                        value = state.query,
                        onValueChange = { action("query", it) },
                        singleLine = true,
                        textStyle = MaterialTheme.typography.bodyMedium.copy(color = palette.inkPrimary),
                        cursorBrush = SolidColor(palette.accent),
                        keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
                        keyboardActions = KeyboardActions(onSearch = { action("query", state.query) }),
                        modifier = Modifier
                            .fillMaxWidth()
                            .semantics { contentDescription = "Search mail, deadlines, or codes" },
                    )
                }

                if (state.query.isNotEmpty()) {
                    AccessibleIconAction(
                        glyph = LineGlyph.Close,
                        contentDescription = "Clear search",
                        tint = palette.inkMuted,
                        onClick = { action("query", "") },
                    )
                }
            }

            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .horizontalScroll(rememberScrollState()),
                horizontalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                SampleSearchQueries.forEach { term ->
                    val active = state.query.equals(term, ignoreCase = true)
                    Box(
                        modifier = Modifier
                            .sizeIn(minHeight = 34.dp)
                            .clip(RoundedCornerShape(999.dp))
                            .background(if (active) palette.bgActiveTint else palette.bgChip)
                            .border(
                                width = 1.dp,
                                color = if (active) palette.accent else palette.borderHairline,
                                shape = RoundedCornerShape(999.dp),
                            )
                            .clickable(role = Role.Button) {
                                action("query", if (active) "" else term)
                            }
                            .padding(horizontal = 12.dp, vertical = 7.dp),
                        contentAlignment = Alignment.Center,
                    ) {
                        Text(
                            text = term,
                            style = MaterialTheme.typography.labelMedium.copy(
                                fontWeight = if (active) FontWeight.SemiBold else FontWeight.Medium,
                            ),
                            color = if (active) palette.accent else palette.inkSecondary,
                            maxLines = 1,
                        )
                    }
                }
            }
        }
        HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)

        if (state.busy && state.rows.isEmpty()) PendingRows() else LazyColumn(
            state = rememberReaderList(state),
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth(),
            contentPadding = PaddingValues(bottom = 16.dp),
        ) {
            if (matchingCodes.isNotEmpty()) {
                item(key = "search_codes_band") {
                    RecentCodesBand(
                        rows = matchingCodes,
                        totalCodes = matchingCodes.size,
                        palette = palette,
                        nowSeconds = nowSeconds,
                        showSeeAll = false,
                        title = "MATCHING CODES",
                        action = action,
                    )
                }
            }

            if (state.rows.isEmpty()) {
                item(key = "search_empty") {
                    EmptyListState(
                        title = if (state.query.isBlank()) "Search your synced Inbox" else "No matches for \"${state.query}\"",
                        subtitle = if (state.query.isBlank()) {
                            "Search the relay by sender, subject, category or preview."
                        } else {
                            "Try another sender, topic, or clear the query."
                        },
                        palette = palette,
                        actionLabel = if (state.query.isNotBlank()) "Clear search" else null,
                        onAction = { action("query", "") },
                    )
                }
            } else {
                itemsIndexed(items = state.rows, key = { idx, row -> "s_${idx}_${row.id}" }) { _, row ->
                    ScheduleRailMailRow(
                        row = row,
                        timing = computeRailTiming(row, today),
                        palette = palette,
                        onOpen = { action("open", row.id) },
                    )
                }

                if (state.more) {
                    item(key = "search_load_more") {
                        LoadMoreFooter(
                            busy = state.busy,
                            palette = palette,
                            onClick = { action("more", "") },
                        )
                    }
                }
            }
        }
    }
}

@Composable
private fun FoldersContent(
    state: ReaderState,
    palette: ReaderPalette,
    action: (String, String) -> Unit,
) {
    if (state.busy && state.folders.isEmpty()) PendingRows() else LazyColumn(
        state = rememberReaderList(state),
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(bottom = 20.dp),
    ) {
        item(key = "folders_head") {
            ListSectionTitle(title = "PRIVATE FOLDERS", palette = palette)
        }

        if (state.folders.isEmpty()) {
            item(key = "folders_empty") {
                EmptyListState(
                    title = "No folders available",
                    subtitle = "Refresh to sync your private MailCraft folders.",
                    palette = palette,
                    actionLabel = if (!state.busy) "Refresh" else null,
                    onAction = { action("refresh", "") },
                )
            }
        } else {
            itemsIndexed(items = state.folders, key = { idx, folderName -> "fld_${idx}_$folderName" }) { _, folderName ->
                PlainListRow(
                    glyph = LineGlyph.Folder,
                    glyphTint = palette.accent,
                    title = folderName,
                    subtitle = null,
                    trailingText = null,
                    showChevron = true,
                    palette = palette,
                    onClick = { action("folder", folderName) },
                )
            }
        }

        item(key = "controls_head") {
            ListSectionTitle(title = "READER & SECURITY", palette = palette)
        }

        item(key = "ctrl_lock") {
            PlainListRow(
                glyph = LineGlyph.Lock,
                glyphTint = palette.accent,
                title = "App lock",
                subtitle = if (state.lockEnabled) "Lock when leaving the app" else "Stay signed in on this phone",
                trailingText = null,
                showChevron = true,
                palette = palette,
                onClick = { action("lock", "") },
            )
        }

        item(key = "ctrl_theme") {
            PlainListRow(
                glyph = LocalAppearance.current.glyph(),
                glyphTint = palette.inkSecondary,
                title = "Appearance",
                subtitle = LocalAppearance.current.label,
                trailingText = null,
                showChevron = true,
                palette = palette,
                onClick = { action("theme", "") },
            )
        }

        item(key = "ctrl_refresh") {
            PlainListRow(
                glyph = LineGlyph.Refresh,
                glyphTint = palette.inkSecondary,
                title = "Refresh snapshot",
                subtitle = if (state.busy) "Syncing now…" else "Check for committed Inbox changes",
                trailingText = null,
                showChevron = false,
                palette = palette,
                onClick = { if (!state.busy) action("refresh", "") },
            )
        }
    }
}

@Composable
private fun FolderMessagesContent(
    state: ReaderState,
    palette: ReaderPalette,
    nowSeconds: Long,
    today: CalendarDay,
    action: (String, String) -> Unit,
) {
    if (state.busy && state.rows.isEmpty()) PendingRows() else LazyColumn(
        state = rememberReaderList(state),
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(bottom = 16.dp),
    ) {
        if (state.rows.isEmpty()) {
            item(key = "folder_empty") {
                EmptyListState(
                    title = "No messages in ${state.folder.ifBlank { "this folder" }}",
                    subtitle = "Messages filed to this folder appear here.",
                    palette = palette,
                    actionLabel = "Back to folders",
                    onAction = { action("back", "") },
                )
            }
        } else {
            itemsIndexed(items = state.rows, key = { idx, row -> "fm_${idx}_${row.id}" }) { _, row ->
                ScheduleRailMailRow(
                    row = row,
                    timing = computeRailTiming(row, today),
                    palette = palette,
                    onOpen = { action("open", row.id) },
                )
            }

            if (state.more) {
                item(key = "folder_load_more") {
                    LoadMoreFooter(
                        busy = state.busy,
                        palette = palette,
                        onClick = { action("more", "") },
                    )
                }
            }
        }
    }
}

@Composable
private fun DetailContent(
    detail: MailRow?,
    palette: ReaderPalette,
    nowSeconds: Long,
    today: CalendarDay,
    action: (String, String) -> Unit,
) {
    if (detail == null) {
        EmptyListState(
            title = "Message unavailable",
            subtitle = "Return to the list to open another message.",
            palette = palette,
            actionLabel = "Back",
            onAction = { action("back", "") },
        )
        return
    }

    val timing = computeRailTiming(detail, today)
    val hasDeadline = timing.urgency != DeadlineUrgency.None
    val isUrgent = timing.urgency == DeadlineUrgency.Urgent
    val initials = senderInitials(detail.sender.ifBlank { detail.email })

    Column(
        modifier = Modifier
            .fillMaxSize()
            .background(palette.bgSurface)
            .verticalScroll(rememberScrollState())
            .navigationBarsPadding()
            .padding(bottom = 24.dp),
    ) {
        if (hasDeadline) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(if (isUrgent) palette.urgentBg else palette.bgSurfaceSubtle)
                    .padding(horizontal = 14.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                GlyphIcon(
                    glyph = LineGlyph.Clock,
                    tint = if (isUrgent) palette.urgentFg else palette.accent,
                    size = 16.dp,
                )
                Text(
                    text = timing.detailBannerText,
                    style = MaterialTheme.typography.labelMedium.copy(
                        fontSize = 12.5.sp,
                        fontFeatureSettings = "tnum",
                    ),
                    color = if (isUrgent) palette.urgentFg else palette.accent,
                )
            }
            HorizontalDivider(
                thickness = 1.dp,
                color = if (isUrgent) palette.urgentBorder else palette.borderHairline,
            )
        }

        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 14.dp, vertical = 14.dp),
        ) {
            Text(
                text = detail.subject.ifBlank { "(No subject)" },
                style = MaterialTheme.typography.titleMedium.copy(
                    fontSize = 18.sp,
                    lineHeight = 24.sp,
                ),
                color = palette.inkPrimary,
            )

            Spacer(modifier = Modifier.height(12.dp))

            Row(
                modifier = Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Box(
                    modifier = Modifier
                        .size(38.dp)
                        .clip(CircleShape)
                        .background(palette.bgSurfaceSubtle)
                        .border(1.dp, palette.borderStrong, CircleShape),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = initials,
                        style = MaterialTheme.typography.labelMedium.copy(fontWeight = FontWeight.Bold),
                        color = palette.inkSecondary,
                    )
                }

                Column(modifier = Modifier.weight(1f)) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.SpaceBetween,
                    ) {
                        Text(
                            text = detail.sender.ifBlank { detail.email },
                            style = MaterialTheme.typography.titleSmall,
                            color = palette.inkPrimary,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                            modifier = Modifier
                                .weight(1f)
                                .padding(end = 8.dp),
                        )
                        Text(
                            text = formatDetailDate(detail.date),
                            style = MaterialTheme.typography.bodySmall.copy(
                                fontSize = 11.5.sp,
                                fontFeatureSettings = "tnum",
                            ),
                            color = palette.inkMuted,
                            maxLines = 1,
                        )
                    }

                    if (detail.email.isNotBlank()) {
                        Text(
                            text = detail.email,
                            style = MaterialTheme.typography.bodySmall,
                            color = palette.inkMuted,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
            }

            val hasMetaPills = detail.folder.isNotBlank() || detail.important || detail.categories.isNotEmpty()
            if (hasMetaPills) {
                Spacer(modifier = Modifier.height(10.dp))
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .horizontalScroll(rememberScrollState()),
                    horizontalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    if (detail.folder.isNotBlank()) {
                        DetailMetaChip(label = detail.folder, highlighted = false, palette = palette)
                    }
                    if (detail.important) {
                        DetailMetaChip(label = "Important", highlighted = true, palette = palette)
                    }
                    detail.categories.distinct().forEach { category ->
                        if (category.isNotBlank() && !category.equals(detail.folder, true) &&
                            !(detail.important && category.equals("Important", true))) {
                            DetailMetaChip(
                                label = category,
                                highlighted = category.equals("Important", ignoreCase = true),
                                palette = palette,
                            )
                        }
                    }
                }
            }
        }

        HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)

        if (detail.code.isNotBlank()) {
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(start = 14.dp, end = 14.dp, top = 12.dp)
                    .clip(RoundedCornerShape(10.dp))
                    .background(palette.bgSurfaceSubtle)
                    .border(1.dp, palette.borderHairline, RoundedCornerShape(10.dp))
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.SpaceBetween,
            ) {
                Column(modifier = Modifier.weight(1f)) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(5.dp),
                    ) {
                        GlyphIcon(glyph = LineGlyph.Key, tint = palette.inkMuted, size = 13.dp)
                        Text(
                            text = "VERIFICATION CODE · ${formatAge(detail.date, nowSeconds).uppercase()}",
                            style = MaterialTheme.typography.labelSmall.copy(fontFeatureSettings = "tnum"),
                            color = palette.inkMuted,
                        )
                    }
                    Spacer(modifier = Modifier.height(2.dp))
                    Text(
                        text = formatCodeForDisplay(detail.code),
                        style = TextStyle(
                            fontFamily = FontFamily.Monospace,
                            fontWeight = FontWeight.Bold,
                            fontSize = 21.sp,
                            letterSpacing = 2.sp,
                            fontFeatureSettings = "tnum",
                        ),
                        color = palette.accent,
                    )
                }

                CopyCodePill(
                    sender = detail.sender,
                    palette = palette,
                    onCopy = { action("copy", detail.code) },
                )
            }
        }

        if (detail.excluded) {
            SummaryBox(
                title = "NEVER-SCAN EXCLUSION",
                trailing = "LOCAL ONLY",
                text = "This sender is on your never-scan exclusion list. Content stays local and is not sent to AI providers.",
                accentBarColor = palette.borderStrong,
                palette = palette,
            )
        } else if (detail.summary.isNotBlank()) {
            SummaryBox(
                title = "SUMMARY",
                trailing = "UNTRUSTED PREVIEW",
                text = detail.summary,
                accentBarColor = palette.accent,
                palette = palette,
            )
        }

        key(detail.id, detail.rich) { MessageBody(detail) }
    }
}

@Composable
private fun SummaryBox(
    title: String,
    trailing: String,
    text: String,
    accentBarColor: Color,
    palette: ReaderPalette,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(start = 14.dp, end = 14.dp, top = 12.dp)
            .height(IntrinsicSize.Min)
            .clip(RoundedCornerShape(10.dp))
            .background(palette.bgPaper)
            .border(1.dp, palette.borderHairline, RoundedCornerShape(10.dp)),
    ) {
        Box(
            modifier = Modifier
                .width(3.dp)
                .fillMaxHeight()
                .background(accentBarColor),
        )
        Column(
            modifier = Modifier
                .weight(1f)
                .padding(horizontal = 12.dp, vertical = 10.dp),
            verticalArrangement = Arrangement.spacedBy(4.dp),
        ) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = title,
                    style = MaterialTheme.typography.labelSmall,
                    color = palette.inkMuted,
                )
                Text(
                    text = trailing,
                    style = MaterialTheme.typography.labelSmall,
                    color = palette.inkMuted,
                )
            }
            SelectionContainer {
                Text(
                    text = text,
                    style = MaterialTheme.typography.bodySmall.copy(
                        fontSize = 13.sp,
                        lineHeight = 19.sp,
                    ),
                    color = palette.inkSecondary,
                )
            }
        }
    }
}

@Composable
private fun DetailMetaChip(
    label: String,
    highlighted: Boolean,
    palette: ReaderPalette,
) {
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(5.dp))
            .background(if (highlighted) palette.bgActiveTint else palette.bgSurfaceSubtle)
            .border(
                width = 1.dp,
                color = if (highlighted) Color.Transparent else palette.borderHairline,
                shape = RoundedCornerShape(5.dp),
            )
            .padding(horizontal = 8.dp, vertical = 3.dp),
    ) {
        Text(
            text = label,
            style = MaterialTheme.typography.labelMedium.copy(
                fontSize = 11.sp,
                fontWeight = if (highlighted) FontWeight.SemiBold else FontWeight.Medium,
            ),
            color = if (highlighted) palette.accent else palette.inkSecondary,
            maxLines = 1,
        )
    }
}

@Composable
private fun ListSectionTitle(
    title: String,
    palette: ReaderPalette,
) {
    Text(
        text = title,
        style = MaterialTheme.typography.labelSmall,
        color = palette.inkMuted,
        modifier = Modifier
            .fillMaxWidth()
            .background(palette.bgPaper)
            .padding(start = 14.dp, end = 14.dp, top = 14.dp, bottom = 6.dp)
            .semantics { heading() },
    )
    HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)
}

@Composable
private fun PlainListRow(
    glyph: LineGlyph,
    glyphTint: Color,
    title: String,
    subtitle: String?,
    trailingText: String?,
    showChevron: Boolean,
    palette: ReaderPalette,
    onClick: () -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .sizeIn(minHeight = 52.dp)
            .background(palette.bgSurface)
            .clickable(role = Role.Button, onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        GlyphIcon(glyph = glyph, tint = glyphTint, size = 19.dp)

        Column(modifier = Modifier.weight(1f)) {
            Text(
                text = title,
                style = MaterialTheme.typography.bodyMedium.copy(fontWeight = FontWeight.Medium),
                color = palette.inkPrimary,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            if (!subtitle.isNullOrBlank()) {
                Text(
                    text = subtitle,
                    style = MaterialTheme.typography.bodySmall,
                    color = palette.inkMuted,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }

        if (!trailingText.isNullOrBlank()) {
            Text(
                text = trailingText,
                style = MaterialTheme.typography.labelMedium,
                color = palette.inkMuted,
            )
        }

        if (showChevron) {
            GlyphIcon(glyph = LineGlyph.ChevronRight, tint = palette.inkMuted, size = 16.dp)
        }
    }
    HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)
}

@Composable
private fun LoadMoreFooter(
    busy: Boolean,
    palette: ReaderPalette,
    onClick: () -> Unit,
) {
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 16.dp, vertical = 14.dp),
        contentAlignment = Alignment.Center,
    ) {
        FilledTonalButton(
            onClick = onClick,
            enabled = !busy,
            colors = ButtonDefaults.filledTonalButtonColors(
                containerColor = palette.bgSurfaceSubtle,
                contentColor = palette.accent,
            ),
            border = BorderStroke(1.dp, palette.borderHairline),
            modifier = Modifier.sizeIn(minHeight = 44.dp),
        ) {
            Text(
                text = if (busy) "Loading…" else "Load more",
                style = MaterialTheme.typography.labelMedium.copy(fontSize = 13.sp),
            )
        }
    }
}

@Composable
private fun EmptyListState(
    title: String,
    subtitle: String,
    palette: ReaderPalette,
    actionLabel: String?,
    onAction: () -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 24.dp, vertical = 48.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Text(
            text = title,
            style = MaterialTheme.typography.titleSmall.copy(fontSize = 15.sp),
            color = palette.inkPrimary,
            textAlign = TextAlign.Center,
        )
        Text(
            text = subtitle,
            style = MaterialTheme.typography.bodySmall,
            color = palette.inkMuted,
            textAlign = TextAlign.Center,
        )
        if (!actionLabel.isNullOrBlank()) {
            Spacer(modifier = Modifier.height(4.dp))
            Button(
                onClick = onAction,
                colors = ButtonDefaults.buttonColors(
                    containerColor = palette.accent,
                    contentColor = palette.accentOn,
                ),
                modifier = Modifier.sizeIn(minHeight = 44.dp),
            ) {
                Text(
                    text = actionLabel,
                    style = MaterialTheme.typography.labelMedium.copy(fontSize = 13.sp),
                )
            }
        }
    }
}

@Composable
private fun ReaderBottomNav(
    screen: String,
    palette: ReaderPalette,
    action: (String, String) -> Unit,
) {
    val inboxSelected = screen == "inbox" || screen == "unread" || screen == "important"
    val codesSelected = screen == "codes"
    val searchSelected = screen == "search"
    val foldersSelected = screen == "folders" || screen == "folder"

    Surface(
        color = palette.bgSurface,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(modifier = Modifier.navigationBarsPadding()) {
            HorizontalDivider(thickness = 1.dp, color = palette.borderHairline)
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .height(66.dp)
                    .padding(horizontal = 6.dp)
                    .tabHighlight(screen, palette.bgActiveTint),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                BottomNavItem(
                    label = "Inbox",
                    glyph = LineGlyph.Inbox,
                    selected = inboxSelected,
                    palette = palette,
                    modifier = Modifier.weight(1f),
                    onClick = { action("tab", "inbox") },
                )
                BottomNavItem(
                    label = "Codes",
                    glyph = LineGlyph.Key,
                    selected = codesSelected,
                    palette = palette,
                    modifier = Modifier.weight(1f),
                    onClick = { action("tab", "codes") },
                )
                BottomNavItem(
                    label = "Search",
                    glyph = LineGlyph.Search,
                    selected = searchSelected,
                    palette = palette,
                    modifier = Modifier.weight(1f),
                    onClick = { action("tab", "search") },
                )
                BottomNavItem(
                    label = "Folders",
                    glyph = LineGlyph.Folder,
                    selected = foldersSelected,
                    palette = palette,
                    modifier = Modifier.weight(1f),
                    onClick = { action("tab", "folders") },
                )
            }
        }
    }
}

@Composable
private fun BottomNavItem(
    label: String,
    glyph: LineGlyph,
    selected: Boolean,
    palette: ReaderPalette,
    modifier: Modifier = Modifier,
    onClick: () -> Unit,
) {
    val contentColor by animateColorAsState(
        if (selected) palette.accent else palette.inkMuted, tween(150), label = "Tab tint"
    )
    val size by animateFloatAsState(if (selected) 1.08f else 1f, tween(170), label = "Tab emphasis")

    Column(
        modifier = modifier
            .sizeIn(minHeight = 52.dp)
            .clickable(role = Role.Tab, onClick = onClick)
            .semantics(mergeDescendants = true) {
                this.selected = selected
                role = Role.Tab
                contentDescription = label
            },
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
    ) {
        Box(
            modifier = Modifier
                .width(54.dp)
                .height(30.dp)
                .graphicsLayer { scaleX = size; scaleY = size },
            contentAlignment = Alignment.Center,
        ) {
            GlyphIcon(glyph = glyph, tint = contentColor, size = 20.dp)
        }
        Spacer(modifier = Modifier.height(3.dp))
        Text(
            text = label,
            style = MaterialTheme.typography.labelMedium.copy(
                fontSize = 11.sp,
                fontWeight = if (selected) FontWeight.Bold else FontWeight.Medium,
            ),
            color = contentColor,
            maxLines = 1,
        )
    }
}

@Composable
private fun AccessibleIconAction(
    glyph: LineGlyph,
    contentDescription: String,
    tint: Color,
    enabled: Boolean = true,
    onClick: () -> Unit,
) {
    Box(
        modifier = Modifier
            .sizeIn(minWidth = 48.dp, minHeight = 48.dp)
            .clip(CircleShape)
            .clickable(
                enabled = enabled,
                role = Role.Button,
                onClickLabel = contentDescription,
                onClick = onClick,
            )
            .clearAndSetSemantics {
                this.contentDescription = contentDescription
                this.role = Role.Button
            },
        contentAlignment = Alignment.Center,
    ) {
        GlyphIcon(glyph = glyph, tint = tint, size = 20.dp)
    }
}

@Composable
private fun GlyphIcon(
    glyph: LineGlyph,
    tint: Color,
    size: Dp,
) {
    Canvas(modifier = Modifier.size(size)) {
        val w = this.size.width
        val h = this.size.height
        val s = Stroke(
            width = (w * 0.085f).coerceAtLeast(1.6.dp.toPx()),
            cap = StrokeCap.Round,
            join = StrokeJoin.Round,
        )
        fun pt(x: Float, y: Float) = Offset(w * (x / 24f), h * (y / 24f))

        when (glyph) {
            LineGlyph.Inbox -> {
                val tray = Path().apply {
                    moveTo(w * 2f / 24f, h * 12f / 24f)
                    lineTo(w * 8f / 24f, h * 12f / 24f)
                    lineTo(w * 10f / 24f, h * 15f / 24f)
                    lineTo(w * 14f / 24f, h * 15f / 24f)
                    lineTo(w * 16f / 24f, h * 12f / 24f)
                    lineTo(w * 22f / 24f, h * 12f / 24f)
                }
                val box = Path().apply {
                    moveTo(w * 5.5f / 24f, h * 5f / 24f)
                    lineTo(w * 18.5f / 24f, h * 5f / 24f)
                    lineTo(w * 22f / 24f, h * 12f / 24f)
                    lineTo(w * 22f / 24f, h * 19f / 24f)
                    lineTo(w * 2f / 24f, h * 19f / 24f)
                    lineTo(w * 2f / 24f, h * 12f / 24f)
                    close()
                }
                drawPath(box, tint, style = s)
                drawPath(tray, tint, style = s)
            }
            LineGlyph.Key -> {
                drawCircle(tint, radius = w * 4.2f / 24f, center = pt(7.5f, 15.5f), style = s)
                drawLine(tint, pt(10.8f, 12.2f), pt(20.5f, 2.5f), strokeWidth = s.width, cap = StrokeCap.Round)
                drawLine(tint, pt(16.5f, 6.5f), pt(19.5f, 9.5f), strokeWidth = s.width, cap = StrokeCap.Round)
                drawLine(tint, pt(19f, 4f), pt(21.5f, 6.5f), strokeWidth = s.width, cap = StrokeCap.Round)
            }
            LineGlyph.Search -> {
                drawCircle(tint, radius = w * 6.8f / 24f, center = pt(10.8f, 10.8f), style = s)
                drawLine(tint, pt(15.8f, 15.8f), pt(20.5f, 20.5f), strokeWidth = s.width, cap = StrokeCap.Round)
            }
            LineGlyph.Folder -> {
                val p = Path().apply {
                    moveTo(w * 3f / 24f, h * 6f / 24f)
                    lineTo(w * 9.5f / 24f, h * 6f / 24f)
                    lineTo(w * 11.5f / 24f, h * 8.5f / 24f)
                    lineTo(w * 21f / 24f, h * 8.5f / 24f)
                    lineTo(w * 21f / 24f, h * 19f / 24f)
                    lineTo(w * 3f / 24f, h * 19f / 24f)
                    close()
                }
                drawPath(p, tint, style = s)
            }
            LineGlyph.Bell -> {
                val bell = Path().apply {
                    moveTo(w * .14f, h * .76f)
                    cubicTo(w * .32f, h * .60f, w * .09f, h * .13f, w * .5f, h * .13f)
                    cubicTo(w * .91f, h * .13f, w * .68f, h * .60f, w * .86f, h * .76f)
                    close()
                }
                drawPath(bell, tint, style = s)
                drawLine(tint, pt(11f, 21f), pt(13f, 21f), strokeWidth = s.width, cap = StrokeCap.Round)
            }
            LineGlyph.Lock -> {
                drawRoundRect(
                    color = tint,
                    topLeft = pt(4.5f, 11f),
                    size = Size(w * 15f / 24f, h * 10f / 24f),
                    cornerRadius = CornerRadius(w * 2.2f / 24f),
                    style = s,
                )
                val shackle = Path().apply {
                    moveTo(w * 8f / 24f, h * 11f / 24f)
                    lineTo(w * 8f / 24f, h * 7.5f / 24f)
                    cubicTo(
                        w * 8f / 24f, h * 4f / 24f,
                        w * 16f / 24f, h * 4f / 24f,
                        w * 16f / 24f, h * 7.5f / 24f,
                    )
                    lineTo(w * 16f / 24f, h * 11f / 24f)
                }
                drawPath(shackle, tint, style = s)
            }
            LineGlyph.SystemTheme -> {
                drawCircle(tint, radius = w * .39f, style = s)
                drawArc(tint, startAngle = 90f, sweepAngle = 180f, useCenter = true,
                    topLeft = pt(3f, 3f), size = Size(w * .75f, h * .75f))
            }
            LineGlyph.Sun -> {
                drawCircle(tint, radius = w * 4f / 24f, center = pt(12f, 12f), style = s)
                val rays = listOf(
                    pt(12f, 2.5f) to pt(12f, 5f),
                    pt(12f, 19f) to pt(12f, 21.5f),
                    pt(2.5f, 12f) to pt(5f, 12f),
                    pt(19f, 12f) to pt(21.5f, 12f),
                    pt(5.2f, 5.2f) to pt(7f, 7f),
                    pt(17f, 17f) to pt(18.8f, 18.8f),
                    pt(18.8f, 5.2f) to pt(17f, 7f),
                    pt(7f, 17f) to pt(5.2f, 18.8f),
                )
                rays.forEach { (a, b) ->
                    drawLine(tint, a, b, strokeWidth = s.width, cap = StrokeCap.Round)
                }
            }
            LineGlyph.Moon -> {
                val p = Path().apply {
                    moveTo(w * 19.8f / 24f, h * 14.2f / 24f)
                    cubicTo(
                        w * 18.2f / 24f, h * 18.5f / 24f,
                        w * 13.5f / 24f, h * 21f / 24f,
                        w * 9f / 24f, h * 19.6f / 24f,
                    )
                    cubicTo(
                        w * 4.5f / 24f, h * 18.2f / 24f,
                        w * 2.5f / 24f, h * 13.2f / 24f,
                        w * 4.3f / 24f, h * 8.8f / 24f,
                    )
                    cubicTo(
                        w * 5.6f / 24f, h * 5.5f / 24f,
                        w * 8.8f / 24f, h * 3.6f / 24f,
                        w * 12.2f / 24f, h * 3.8f / 24f,
                    )
                    cubicTo(
                        w * 10.2f / 24f, h * 7.2f / 24f,
                        w * 10.8f / 24f, h * 11.8f / 24f,
                        w * 14.2f / 24f, h * 13.8f / 24f,
                    )
                    cubicTo(
                        w * 16f / 24f, h * 14.8f / 24f,
                        w * 18f / 24f, h * 14.9f / 24f,
                        w * 19.8f / 24f, h * 14.2f / 24f,
                    )
                    close()
                }
                drawPath(p, tint, style = s)
            }
            LineGlyph.Refresh -> {
                drawArc(
                    color = tint,
                    startAngle = -140f,
                    sweepAngle = 290f,
                    useCenter = false,
                    topLeft = pt(4f, 4f),
                    size = Size(w * 16f / 24f, h * 16f / 24f),
                    style = s,
                )
                val head = Path().apply {
                    moveTo(w * 16.5f / 24f, h * 3.5f / 24f)
                    lineTo(w * 20f / 24f, h * 7.5f / 24f)
                    lineTo(w * 15f / 24f, h * 8f / 24f)
                }
                drawPath(head, tint, style = s)
            }
            LineGlyph.Back -> {
                drawLine(tint, pt(19f, 12f), pt(5.5f, 12f), strokeWidth = s.width, cap = StrokeCap.Round)
                val arrow = Path().apply {
                    moveTo(w * 11.5f / 24f, h * 6f / 24f)
                    lineTo(w * 5.5f / 24f, h * 12f / 24f)
                    lineTo(w * 11.5f / 24f, h * 18f / 24f)
                }
                drawPath(arrow, tint, style = s)
            }
            LineGlyph.Copy -> {
                drawRoundRect(
                    color = tint,
                    topLeft = pt(9f, 9f),
                    size = Size(w * 12f / 24f, h * 12f / 24f),
                    cornerRadius = CornerRadius(w * 2f / 24f),
                    style = s,
                )
                val back = Path().apply {
                    moveTo(w * 6f / 24f, h * 15f / 24f)
                    lineTo(w * 4.5f / 24f, h * 15f / 24f)
                    lineTo(w * 4.5f / 24f, h * 4.5f / 24f)
                    lineTo(w * 15f / 24f, h * 4.5f / 24f)
                    lineTo(w * 15f / 24f, h * 6f / 24f)
                }
                drawPath(back, tint, style = s)
            }
            LineGlyph.Clock -> {
                drawCircle(tint, radius = w * 8.5f / 24f, center = pt(12f, 12f), style = s)
                drawLine(tint, pt(12f, 7.5f), pt(12f, 12f), strokeWidth = s.width, cap = StrokeCap.Round)
                drawLine(tint, pt(12f, 12f), pt(15.5f, 14f), strokeWidth = s.width, cap = StrokeCap.Round)
            }
            LineGlyph.Shield -> {
                val p = Path().apply {
                    moveTo(w * 12f / 24f, h * 3f / 24f)
                    lineTo(w * 19.5f / 24f, h * 6f / 24f)
                    lineTo(w * 19.5f / 24f, h * 12.2f / 24f)
                    cubicTo(
                        w * 19.5f / 24f, h * 16.8f / 24f,
                        w * 16f / 24f, h * 19.8f / 24f,
                        w * 12f / 24f, h * 21.2f / 24f,
                    )
                    cubicTo(
                        w * 8f / 24f, h * 19.8f / 24f,
                        w * 4.5f / 24f, h * 16.8f / 24f,
                        w * 4.5f / 24f, h * 12.2f / 24f,
                    )
                    lineTo(w * 4.5f / 24f, h * 6f / 24f)
                    close()
                }
                drawPath(p, tint, style = s)
            }
            LineGlyph.ChevronRight -> {
                val p = Path().apply {
                    moveTo(w * 9.5f / 24f, h * 6.5f / 24f)
                    lineTo(w * 15f / 24f, h * 12f / 24f)
                    lineTo(w * 9.5f / 24f, h * 17.5f / 24f)
                }
                drawPath(p, tint, style = s)
            }
            LineGlyph.Close -> {
                drawLine(tint, pt(6.5f, 6.5f), pt(17.5f, 17.5f), strokeWidth = s.width, cap = StrokeCap.Round)
                drawLine(tint, pt(17.5f, 6.5f), pt(6.5f, 17.5f), strokeWidth = s.width, cap = StrokeCap.Round)
            }
        }
    }
}

private data class CalendarDay(
    val year: Int,
    val month: Int, // 1..12
    val day: Int,   // 1..31
)

private fun currentCalendarDay(nowSeconds: Long): CalendarDay {
    val cal = Calendar.getInstance()
    cal.timeInMillis = nowSeconds * 1000L
    return CalendarDay(
        year = cal.get(Calendar.YEAR),
        month = cal.get(Calendar.MONTH) + 1,
        day = cal.get(Calendar.DAY_OF_MONTH),
    )
}

private fun parseIsoDate(iso: String): CalendarDay? {
    val trimmed = iso.trim()
    if (trimmed.length != 10 || trimmed[4] != '-' || trimmed[7] != '-') return null
    val year = trimmed.substring(0, 4).toIntOrNull() ?: return null
    val month = trimmed.substring(5, 7).toIntOrNull() ?: return null
    val day = trimmed.substring(8, 10).toIntOrNull() ?: return null
    if (month !in 1..12 || day !in 1..31) return null
    return CalendarDay(year, month, day)
}

private fun julianDayNumber(d: CalendarDay): Int {
    val a = (14 - d.month) / 12
    val y = d.year + 4800 - a
    val m = d.month + 12 * a - 3
    return d.day + (153 * m + 2) / 5 + 365 * y + y / 4 - y / 100 + y / 400 - 32045
}

private fun formatMonthDay(d: CalendarDay): String {
    val monthName = MonthShortNames.getOrElse(d.month - 1) { "Jan" }
    return "$monthName ${d.day}"
}

private fun computeRailTiming(
    row: MailRow,
    today: CalendarDay,
): RailTiming {
    val parsedDue = parseIsoDate(row.due)
    if (parsedDue != null) {
        val delta = julianDayNumber(parsedDue) - julianDayNumber(today)
        val shortDate = formatMonthDay(parsedDue)
        return when {
            delta < 0 -> RailTiming(
                primaryLabel = shortDate,
                secondaryLabel = "OVERDUE",
                urgency = DeadlineUrgency.Urgent,
                detailBannerText = "Overdue · ${row.due}",
            )
            delta == 0 -> RailTiming(
                primaryLabel = "Today",
                secondaryLabel = "DUE",
                urgency = DeadlineUrgency.Urgent,
                detailBannerText = "Due today · ${row.due}",
            )
            delta == 1 -> RailTiming(
                primaryLabel = "Tomorrow",
                secondaryLabel = "1D LEFT",
                urgency = DeadlineUrgency.Urgent,
                detailBannerText = "Due tomorrow · ${row.due}",
            )
            else -> RailTiming(
                primaryLabel = shortDate,
                secondaryLabel = if (delta <= 14) "${delta}D" else "DUE",
                urgency = DeadlineUrgency.Scheduled,
                detailBannerText = "Scheduled · ${row.due}",
            )
        }
    }

    val receivedLabel = formatRailDate(row.date, today)
    val secondary = if (row.code.isNotBlank()) "CODE" else ""
    return RailTiming(
        primaryLabel = receivedLabel,
        secondaryLabel = secondary,
        urgency = DeadlineUrgency.None,
        detailBannerText = "",
    )
}

private fun formatRailDate(unixSeconds: Long, today: CalendarDay): String {
    if (unixSeconds <= 0L) return "--"
    val cal = Calendar.getInstance()
    cal.timeInMillis = unixSeconds * 1000L
    val year = cal.get(Calendar.YEAR)
    val month = cal.get(Calendar.MONTH) + 1
    val day = cal.get(Calendar.DAY_OF_MONTH)
    if (year == today.year && month == today.month && day == today.day) {
        val hour = cal.get(Calendar.HOUR_OF_DAY)
        val minute = cal.get(Calendar.MINUTE)
        return "${twoDigits(hour)}:${twoDigits(minute)}"
    }
    val monthName = MonthShortNames.getOrElse(month - 1) { "Jan" }
    return if (year == today.year) "$monthName $day" else "$monthName ${year % 100}"
}

private fun formatDetailDate(unixSeconds: Long): String {
    if (unixSeconds <= 0L) return ""
    val cal = Calendar.getInstance()
    cal.timeInMillis = unixSeconds * 1000L
    val year = cal.get(Calendar.YEAR)
    val monthName = MonthShortNames.getOrElse(cal.get(Calendar.MONTH)) { "Jan" }
    val day = cal.get(Calendar.DAY_OF_MONTH)
    val hour = cal.get(Calendar.HOUR_OF_DAY)
    val minute = cal.get(Calendar.MINUTE)
    return "$monthName $day, $year · ${twoDigits(hour)}:${twoDigits(minute)}"
}

private fun formatAge(unixSeconds: Long, nowSeconds: Long): String {
    if (unixSeconds <= 0L) return "Recent"
    val diff = (nowSeconds - unixSeconds).coerceAtLeast(0L)
    return when {
        diff < 60L -> "Now"
        diff < 3600L -> "${diff / 60L}m ago"
        diff < 86400L -> "${diff / 3600L}h ago"
        else -> "${diff / 86400L}d ago"
    }
}

private fun formatCodeForDisplay(raw: String): String {
    val clean = raw.trim()
    if (clean.length == 6 && clean.all { it.isDigit() }) {
        return "${clean.substring(0, 3)} ${clean.substring(3, 6)}"
    }
    return clean
}

private fun senderInitials(name: String): String {
    val parts = name.trim().split(' ', '.', '@', '_').filter { it.isNotEmpty() }
    return when {
        parts.isEmpty() -> "?"
        parts.size == 1 -> parts[0].take(2).uppercase()
        else -> "${parts[0].first()}${parts[1].first()}".uppercase()
    }
}

private fun twoDigits(value: Int): String = if (value < 10) "0$value" else value.toString()
