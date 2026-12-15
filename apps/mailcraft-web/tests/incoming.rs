// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
#[path = "../../../crates/model/src/neural_queue.rs"]
mod ledger;
#[path = "../src/snapshot.rs"]
mod snapshot;
use ledger::{MAX_QUEUE, MAX_WAIT, Queue, Retry};
use std::collections::HashSet;
#[test]
fn overlaps_out_of_order_completion_and_reload() {
    let mut q = Queue::new((7, 3, 100));
    for uid in [101, 102, 103, 104, 105] {
        assert!(q.observe(uid, true));
    }
    assert!(!q.observe(103, true));
    assert_eq!(q.due(0, &HashSet::new()), [101, 102, 103, 104, 105]);
    assert_eq!(q.due(0, &HashSet::from([101, 102, 103, 104, 105])), Vec::<u32>::new());
    q.retry(101, 0);
    assert!(q.finish(103));
    assert!(!q.finish(103));
    assert_eq!(q.due(100, &HashSet::from([102])), [104, 105]);
    assert!(q.observe(106, true));
    assert!(q.observe(109, false));
    let fresh: Queue = serde_json::from_slice(&serde_json::to_vec(&q).unwrap()).unwrap();
    assert_eq!(fresh.scope(), (7, 3, 100));
    assert_eq!(fresh.through, 109);
    assert_eq!(fresh.due(2999, &HashSet::new()), [102, 104, 105, 106]);
    assert_eq!(fresh.due(3000, &HashSet::new()), [101, 102, 104, 105, 106]);
}
#[test]
fn ten_active_calls_across_overlapping_runs() {
    let mut q = Queue::new((1, 1, 0));
    for uid in 1..=24 {
        q.observe(uid, true);
    }
    let mut active: HashSet<u32> = q.due(0, &HashSet::new()).into_iter().collect();
    assert_eq!(active.len(), 10);
    assert!(q.due(0, &active).is_empty());
    active.remove(&3);
    q.retry(3, 0);
    assert_eq!(q.due(0, &active), [11]);
    assert_eq!(q.due(3000, &active), [3]);
}
#[test]
fn backoff_tripling_never_expires_or_overflows() {
    let mut r = Retry::default();
    for secs in [3, 9, 27, 81, 243, 729, 900, 900] {
        r.fail(100);
        assert_eq!(r.due, 100 + secs * 1000);
    }
    for _ in 0..500 {
        r.fail(20);
        assert_eq!(r.due, 20 + MAX_WAIT);
    }
    r.fail(u64::MAX);
    assert_eq!(r.due, u64::MAX);
}
#[test]
fn full_queue_can_resume_without_skipped_uids() {
    let mut q = Queue::new((1, 3, 0));
    for i in 1..=MAX_QUEUE as u32 {
        assert!(q.observe(i, true));
    }
    assert_eq!(q.room(), 0);
    assert!(!q.observe(257, true));
    assert!(q.finish(1));
    assert_eq!(q.room(), 1);
    assert!(q.observe(257, true));
    assert!(q.pending.contains_key(&257));
}
