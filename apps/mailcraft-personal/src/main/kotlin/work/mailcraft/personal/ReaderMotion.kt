// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import android.animation.ValueAnimator
import androidx.compose.animation.*
import androidx.compose.animation.core.*
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clipToBounds
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.platform.LocalLayoutDirection
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp

internal fun tabIndex(screen: String) = when (screen) {
    "codes" -> 1
    "search" -> 2
    "folders", "folder" -> 3
    else -> 0
}

internal data class PageKey(val name: String, val identity: String = "") {
    val depth get() = when (name) { "detail" -> 2; "folder" -> 1; else -> 0 }
    val order get() = when (name) { "unread" -> 1; "important" -> 2; else -> tabIndex(name) }
}

internal fun ReaderState.pageKey(filters: Boolean = false) = when (screen) {
    "detail" -> PageKey(screen, detail?.id.orEmpty())
    "folder" -> PageKey(screen, folder)
    "important", "unread" -> PageKey(if (filters) screen else "inbox")
    else -> PageKey(screen)
}

internal val LocalPageActive = compositionLocalOf { true }

// Only an index and a pixel offset survive leaving a list. Nothing is written
// to saved instance state. Discard all positions when the reader is removed.
internal class ListPositions {
    data class Point(val index: Int, val offset: Int, val identity: String)
    val points = mutableMapOf<String, Point>()
}
internal val LocalListPositions = staticCompositionLocalOf { ListPositions() }

@Composable
internal fun rememberReaderList(state: ReaderState): LazyListState {
    val positions = LocalListPositions.current
    val slot = state.screen
    val identity = when (slot) {
        "search" -> state.query
        "folder" -> state.folder
        else -> ""
    }
    val list = remember(slot, identity) {
        val saved = positions.points[slot]?.takeIf { it.identity == identity }
        LazyListState(saved?.index ?: 0, saved?.offset ?: 0)
    }
    DisposableEffect(list) {
        onDispose {
            positions.points[slot] = ListPositions.Point(
                list.firstVisibleItemIndex, list.firstVisibleItemScrollOffset, identity
            )
        }
    }
    return list
}

private fun AnimatedContentTransitionScope<PageKey>.pageMotion(
    filters: Boolean, rtl: Boolean,
): ContentTransform {
    val nested = initialState.depth != targetState.depth &&
        (maxOf(initialState.depth, targetState.depth) == 2 || tabIndex(initialState.name) == tabIndex(targetState.name))
    val forward = if (nested) targetState.depth > initialState.depth else targetState.order > initialState.order
    val direction = if (forward != rtl) 1 else -1
    if (nested) {
        // Keep the message opaque above its parent on both push and pop.
        // The list travels less, so it stays recognizable behind the edge.
        val duration = if (forward) 265 else 235
        val enter = slideInHorizontally(tween(duration)) { direction * if (forward) it else it / 5 }
        val exit = slideOutHorizontally(tween(duration)) { -direction * if (forward) it / 5 else it }
        return ContentTransform(enter, exit, targetContentZIndex = if (forward) 1f else -1f, sizeTransform = null)
    }
    // Fade through the paper between peers. Dense lines of text from two
    // messages should never be legible on top of each other.
    val duration = if (filters) 155 else 190
    val split = if (filters) 50 else 65
    val shift = if (filters) 22 else 12
    val enter = slideInHorizontally(tween(duration - split, split, LinearOutSlowInEasing)) { direction * it / shift } +
        fadeIn(tween(duration - split, split, LinearOutSlowInEasing))
    val exit = slideOutHorizontally(tween(split, easing = FastOutLinearInEasing)) { -direction * it / 26 } +
        fadeOut(tween(split, easing = FastOutLinearInEasing))
    return (enter togetherWith exit).using(null)
}

// The animation key excludes rows, progress and search input. Retain the
// outgoing view only for the transition. It cannot dispatch actions or fetch.
@Composable
internal fun ReaderPages(
    state: ReaderState,
    action: (String, String) -> Unit,
    modifier: Modifier = Modifier,
    filters: Boolean = false,
    content: @Composable (ReaderState, (String, String) -> Unit) -> Unit,
) {
    val target = state.pageKey(filters)
    // With motion disabled, replace the page in the same composition. Even an
    // instantaneous AnimatedContent can retain the old accessibility tree for a frame.
    if (!ValueAnimator.areAnimatorsEnabled()) {
        Box(modifier) { key(target) { content(state, action) } }
        return
    }
    val rtl = LocalLayoutDirection.current == LayoutDirection.Rtl
    val parentActive = LocalPageActive.current
    AnimatedContent(
        targetState = target,
        modifier = modifier.clipToBounds(),
        transitionSpec = { pageMotion(filters, rtl) },
        label = if (filters) "Inbox filter" else "Reader navigation",
    ) { page ->
        val active = page == target && parentActive
        var last by remember { mutableStateOf(state) }
        if (active) SideEffect { last = state }
        val model = if (active) state else last
        CompositionLocalProvider(LocalPageActive provides active) {
            Box(Modifier.fillMaxSize().background(MaterialTheme.colorScheme.background).then(if (active) Modifier else Modifier.clearAndSetSemantics {})) {
                content(model, if (active) action else { _, _ -> })
            }
        }
    }
}

// A single moving highlight travels between the four equally sized icons.
// Read the animated value at draw time, leaving list composition untouched.
@Composable
internal fun Modifier.tabHighlight(screen: String, tint: Color): Modifier {
    val index by animateFloatAsState(tabIndex(screen).toFloat(), tween(215), label = "Selected tab")
    return drawBehind {
        val lane = size.width / 4f
        val center = (index + .5f) * lane
        val x = if (layoutDirection == LayoutDirection.Rtl) size.width - center else center
        val y = (size.height - 3.dp.toPx() - 15.sp.toPx()) / 2
        val width = minOf(54.dp.toPx(), lane)
        drawRoundRect(tint, Offset(x - width / 2, y - 15.dp.toPx()),
            Size(width, 30.dp.toPx()), CornerRadius(15.dp.toPx()))
    }
}

// Short requests finish before the placeholder appears. No infinite shimmer.
@Composable
internal fun PendingRows() {
    val opacity = remember { Animatable(0f) }
    LaunchedEffect(Unit) { opacity.animateTo(1f, tween(135, delayMillis = 110)) }
    val tint = MaterialTheme.colorScheme.onSurface.copy(alpha = .08f)
    Column(Modifier.fillMaxWidth().graphicsLayer { alpha = opacity.value }
        .padding(horizontal = 16.dp, vertical = 12.dp), verticalArrangement = Arrangement.spacedBy(22.dp)) {
        repeat(3) { index ->
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(16.dp)) {
                Box(Modifier.size(36.dp, 10.dp).background(tint, RoundedCornerShape(5.dp)))
                Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(9.dp)) {
                    Box(Modifier.fillMaxWidth(.36f + .08f * index).height(12.dp).background(tint, RoundedCornerShape(6.dp)))
                    Box(Modifier.fillMaxWidth(.92f - .1f * index).height(10.dp).background(tint, RoundedCornerShape(5.dp)))
                }
            }
        }
    }
}
