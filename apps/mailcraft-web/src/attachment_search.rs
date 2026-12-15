// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! Pure attachment search, sorting and summary state for the Server attachments dialog.
//! Kept free of browser/WASM and UI dependencies so it can be tested directly on the host.

use std::cmp::Ordering;

/// Maximum number of Unicode scalar values accepted in an attachment search query.
pub const MAX_QUERY_CHARS: usize = 128;

/// Sort order for the Server attachments list.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum SortOrder {
    #[default]
    NameAsc,
    NameDesc,
    SizeDesc,
    SizeAsc,
}

impl SortOrder {
    /// All supported sort orders in display order.
    pub const ALL: [Self; 4] = [Self::NameAsc, Self::NameDesc, Self::SizeDesc, Self::SizeAsc];

    /// Short label shown in the sort selector.
    pub const fn label(self) -> &'static str {
        match self {
            Self::NameAsc => "Name (A-Z)",
            Self::NameDesc => "Name (Z-A)",
            Self::SizeDesc => "Largest first",
            Self::SizeAsc => "Smallest first",
        }
    }
}

/// Counts and saturating byte totals for the current attachment manifest view.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct MatchSummary {
    pub matched_count: usize,
    pub total_count: usize,
    pub matched_bytes: u64,
    pub total_bytes: u64,
}

struct Entry {
    index: usize,
    name: String,
    name_lower: String,
    size: u64,
}

fn clamp_query_in_place(query: &mut String) {
    if query.len() <= MAX_QUERY_CHARS {
        return;
    }
    let Some((byte_idx, _)) = query.char_indices().nth(MAX_QUERY_CHARS) else {
        return;
    };
    if query.is_char_boundary(byte_idx) {
        query.truncate(byte_idx);
    }
}

fn compare_indices(entries: &[Entry], sort: SortOrder, a_idx: usize, b_idx: usize) -> Ordering {
    let (Some(a), Some(b)) = (entries.get(a_idx), entries.get(b_idx)) else {
        return a_idx.cmp(&b_idx);
    };
    match sort {
        SortOrder::NameAsc => {
            a.name_lower.cmp(&b.name_lower).then_with(|| a.name.cmp(&b.name)).then_with(|| a.size.cmp(&b.size)).then_with(|| a.index.cmp(&b.index))
        }
        SortOrder::NameDesc => {
            b.name_lower.cmp(&a.name_lower).then_with(|| b.name.cmp(&a.name)).then_with(|| a.size.cmp(&b.size)).then_with(|| a.index.cmp(&b.index))
        }
        SortOrder::SizeDesc => {
            b.size.cmp(&a.size).then_with(|| a.name_lower.cmp(&b.name_lower)).then_with(|| a.name.cmp(&b.name)).then_with(|| a.index.cmp(&b.index))
        }
        SortOrder::SizeAsc => {
            a.size.cmp(&b.size).then_with(|| a.name_lower.cmp(&b.name_lower)).then_with(|| a.name.cmp(&b.name)).then_with(|| a.index.cmp(&b.index))
        }
    }
}

/// Cached filter and sort state for a single already-loaded attachment manifest.
#[derive(Default)]
pub struct AttachmentView {
    entries: Vec<Entry>,
    query: String,
    sort: SortOrder,
    cached_query: String,
    cached_sort: SortOrder,
    filter_dirty: bool,
    sort_dirty: bool,
    visible: Vec<usize>,
    summary: MatchSummary,
}

impl AttachmentView {
    /// Load a new message manifest, precomputing lowercase names once and resetting controls.
    pub fn load<'a>(&mut self, items: impl IntoIterator<Item = (&'a str, u64)>) {
        self.entries.clear();
        let mut total_bytes = 0u64;
        for (index, (name, size)) in items.into_iter().enumerate() {
            total_bytes = total_bytes.saturating_add(size);
            self.entries.push(Entry { index, name: name.to_owned(), name_lower: name.to_lowercase(), size });
        }
        self.query.clear();
        self.sort = SortOrder::default();
        self.cached_query.clear();
        self.cached_sort = self.sort;
        self.summary = MatchSummary { matched_count: 0, total_count: self.entries.len(), matched_bytes: 0, total_bytes };
        self.filter_dirty = true;
        self.sort_dirty = true;
        self.sync();
    }

    /// Reset controls and cached view state (used when closing the dialog or switching messages).
    pub fn reset(&mut self) {
        *self = Self::default();
    }

    /// Mutable access to the raw search input buffer for the UI text field.
    pub fn query_mut(&mut self) -> &mut String {
        &mut self.query
    }

    /// Whether the search input currently holds any text.
    pub fn has_query(&self) -> bool {
        !self.query.is_empty()
    }

    /// Clear the current search query while preserving the selected sort order.
    pub fn clear_query(&mut self) {
        if !self.query.is_empty() {
            self.query.clear();
            self.filter_dirty = true;
        }
    }

    /// Current sort order.
    pub fn sort(&self) -> SortOrder {
        self.sort
    }

    /// Select a sort order; marks the cached order dirty only when it changes.
    pub fn set_sort(&mut self, sort: SortOrder) {
        if self.sort != sort {
            self.sort = sort;
            self.sort_dirty = true;
        }
    }

    /// Recompute the filtered and sorted view only when inputs changed.
    /// Returns `true` when work was performed and `false` when the cached view was reused.
    pub fn sync(&mut self) -> bool {
        if !self.filter_dirty && !self.sort_dirty && self.query == self.cached_query && self.sort == self.cached_sort {
            return false;
        }
        clamp_query_in_place(&mut self.query);
        let query_changed = self.query != self.cached_query;
        if !self.filter_dirty && !self.sort_dirty && !query_changed && self.sort == self.cached_sort {
            return false;
        }
        if self.filter_dirty || query_changed {
            let trimmed = self.query.trim();
            let needle = if trimmed.is_empty() { String::new() } else { trimmed.to_lowercase() };
            self.visible.clear();
            let mut matched_bytes = 0u64;
            for entry in &self.entries {
                if needle.is_empty() || entry.name_lower.contains(&needle) {
                    self.visible.push(entry.index);
                    matched_bytes = matched_bytes.saturating_add(entry.size);
                }
            }
            self.summary.matched_count = self.visible.len();
            self.summary.matched_bytes = matched_bytes;
            self.cached_query.clear();
            self.cached_query.push_str(&self.query);
            self.filter_dirty = false;
            self.sort_dirty = true;
        }
        if self.sort_dirty || self.sort != self.cached_sort {
            let entries = &self.entries;
            let sort = self.sort;
            self.visible.sort_unstable_by(|&a, &b| compare_indices(entries, sort, a, b));
            self.cached_sort = self.sort;
            self.sort_dirty = false;
        }
        true
    }

    /// Original manifest indices of the currently matched attachments in sorted order.
    pub fn visible_indices(&self) -> &[usize] {
        &self.visible
    }

    /// Counts and saturating byte totals for the current view.
    pub fn summary(&self) -> MatchSummary {
        self.summary
    }
}
