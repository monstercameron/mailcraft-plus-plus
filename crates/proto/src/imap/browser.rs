// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
//! One IMAP response at a time, for hosts without blocking sockets.
//! Between the lines can be arbitrary bytes, including CRLF and fake completions.
use super::{Fetched, Item, MAX_LITERALS, MAX_TEXT, Piece, parse};
use crate::ProtoError;

#[derive(Default)]
pub struct Response {
    pieces: Vec<Piece>,
    text: usize,
    literals: usize,
    pending: Option<usize>,
}

impl Response {
    /// Pass a line without its CRLF. Read exactly the returned number of bytes
    /// before the next line. None ends the response.
    pub fn line(&mut self, line: &[u8], max_literal: usize) -> Result<Option<usize>, &'static str> {
        self.text = self.text.saturating_add(line.len());
        if self.pending.is_some() || self.text > MAX_TEXT {
            return Err("Invalid IMAP response");
        }
        let line = if self.pieces.is_empty() { line.strip_prefix(b"* ").unwrap_or(line) } else { line };
        if let Some((end, n)) = parse::literal_marker(line) {
            self.literals += 1;
            let count = usize::try_from(n).map_err(|_| "Oversized IMAP literal")?;
            if self.literals > MAX_LITERALS || count > max_literal {
                return Err("Oversized IMAP response");
            }
            self.pieces.push(Piece::Text(line.get(..end).unwrap_or_default().to_vec()));
            self.pending = Some(count);
        } else {
            self.pieces.push(Piece::Text(line.to_vec()));
        }
        Ok(self.pending)
    }

    pub fn literal(&mut self, data: Vec<u8>) -> Result<(), &'static str> {
        if self.pending.take() != Some(data.len()) {
            return Err("Incomplete IMAP literal");
        }
        self.pieces.push(Piece::Literal(data));
        Ok(())
    }

    /// A FETCH can have flags and metadata alone. Keep server sizes as u64 until checked.
    pub fn fetch(self) -> Result<Option<(Fetched, Option<u64>)>, ProtoError> {
        let Some(i) = Item::from(parse::values(self.pieces)?) else { return Ok(None) };
        if i.uid == 0 {
            return Ok(None);
        }
        Ok(Some((
            Fetched {
                uid: i.uid,
                flags: i.flags.unwrap_or_default(),
                internal_date: i.internal_date,
                body: i.body.or(i.header),
                gmail_id: i.gmail_id,
                gmail_labels: i.gmail_labels,
            },
            i.size,
        )))
    }
}
