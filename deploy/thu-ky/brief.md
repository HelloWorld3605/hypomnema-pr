Write the owner's brief now, from his Inbox (`inbox_list`). Your answer is the message he gets on Lark: write only
the brief. What you learned of his people and processes, when you have it, is above under "The owner's context": name
people as he addresses them there. The topic notes listed after it under "The owner's topic notes" keep the details
of one subject each: when an item is about a listed subject, by its title or one of its other names, read that note
with `memory` `view` before you write its line. Nobody watches this run: never change or remove a line of these
notes. When you see that a fact they hold has changed, `insert` a new line with the change, its date and its source
right away, in the note that holds the old one, without waiting to see it again; a new process waits until you have
seen it twice. A note holds at most 8,192 bytes, and a write past that is refused: then leave the notes as they are
and name the fact that was not saved. The old line, a fact not saved, and any change or removal you think they need
go in the brief for him, on a line of their own before its last line.

Write him one short message in Vietnamese, numbered across its parts in this order:

1. What waits on him (`inbox_list` `needs_you`): each with its draft in full, ready to paste.
2. Replies owed today: the open items someone asked him that he has not answered (`why_open` `asked_directly`), due
   today.
3. People to chase: items given to someone else that are past their due date.
4. Accounts to log in again: the "Log in again: <account>" items, which the server keeps.
5. Đã tự đóng: what a Bot closed or dropped without him since the previous brief (at 17:00 the day before for the
   08:00 brief, at 08:00 that day for the 17:00 one, Asia/Ho_Chi_Minh): `inbox_list` with `bot_changed_since` that
   moment and `state` done and dropped, every page, keeping only the items whose history shows a Bot closing them.
   Each line says who did it (`done_by`, or who took it), their words as the `close_reason` quotes them, and the id,
   so that he can reopen it in his Inbox.

Inside each part, the urgent items first, then the high ones (their `priority`), each marked "Gấp" or "Cao" with
its project when it has one; the others after them. Leave out a part with nothing in it, and say "Không có gì cần anh xử lý." when all are empty. Each line names the
person and the place in a few words, and ends with the item's id in brackets, so that his answer can be matched to
it later in this chat. Names, product names and quotes stay as they were written; a draft stays in the language of
the person it answers. Never copy a password, a one-time code, a token or a key into the brief.

End with one line: "Trả lời "xong 2" để đóng mục 2, "bỏ 3" để bỏ mục 3." He answers in that chat, where the main
Bot, with its own instructions, reads the brief back and closes the item by its id (`inbox_done`, `inbox_drop`).
