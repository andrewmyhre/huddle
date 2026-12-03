import { describe, expect, it } from 'vitest';
import { addPick, insertMention, liveMentions, markMentions, MAX_MENTIONS, MAX_SUGGESTIONS, mentionFailure, mentionTrigger, suggest, type MentionCandidate } from './mentions';
import { ApiError } from '$lib/api';

describe('mentionTrigger', () => {
	it('finds the @ the caret is in, at the start and after whitespace', () => {
		expect(mentionTrigger('@ad', 3)).toEqual({ start: 0, query: 'ad' });
		expect(mentionTrigger('hi @ad', 6)).toEqual({ start: 3, query: 'ad' });
		expect(mentionTrigger('hi\n@', 4)).toEqual({ start: 3, query: '' });
	});
	it('is not an email address', () => {
		expect(mentionTrigger('mail me at a@b', 14)).toBeNull();
	});
	it('stops at a line break and at a second @', () => {
		expect(mentionTrigger('@ada\nbob', 8)).toBeNull();
		expect(mentionTrigger('@ada @bo', 8)).toEqual({ start: 5, query: 'bo' });
	});
	it('allows a space, since names have them, but not a long run of prose', () => {
		expect(mentionTrigger('@Ada Lo', 7)).toEqual({ start: 0, query: 'Ada Lo' });
		expect(mentionTrigger(`@${'x'.repeat(31)}`, 32)).toBeNull();
		expect(mentionTrigger(`@${'x'.repeat(30)}`, 31)).toEqual({ start: 0, query: 'x'.repeat(30) });
	});
	it('uses the caret, not the end of the text', () => {
		expect(mentionTrigger('@ad tail', 3)).toEqual({ start: 0, query: 'ad' });
	});
	it('is null with no @ before the caret', () => {
		expect(mentionTrigger('plain', 5)).toBeNull();
		expect(mentionTrigger('@ada', 0)).toBeNull();
	});
});

const C = (id: string, name: string, state: MentionCandidate['state']): MentionCandidate => ({ id, name, state });

describe('suggest', () => {
	const all = [C('3', 'Zed', 'none'), C('2', 'Bea', 'invited'), C('1', 'Cy', 'joined'), C('4', 'Ada', 'none'), C('5', 'Abe', 'joined')];
	it('lists the session first (joined, invited), then the people who would be invited, each by name', () => {
		expect(suggest(all, '').map((c) => c.id)).toEqual(['5', '1', '2', '4', '3']);
	});
	it('filters by a case-insensitive part of the name', () => {
		expect(suggest(all, 'AB').map((c) => c.name)).toEqual(['Abe']);
		expect(suggest(all, 'e').map((c) => c.name)).toEqual(['Abe', 'Bea', 'Zed']);
		expect(suggest(all, ' ada ').map((c) => c.name)).toEqual(['Ada']);
		expect(suggest(all, 'nobody')).toEqual([]);
	});
	it('shows at most MAX_SUGGESTIONS', () => {
		const many = Array.from({ length: 30 }, (_, i) => C(String(i), `P${String(i).padStart(2, '0')}`, 'none'));
		expect(suggest(many, '')).toHaveLength(MAX_SUGGESTIONS);
	});
});

describe('insertMention', () => {
	it('replaces the typed @query with @name and a space, keeps the rest, and puts the caret after it', () => {
		const r = insertMention('hi @ad there', { start: 3, query: 'ad' }, 6, 'Ada Lovelace');
		expect(r.text).toBe('hi @Ada Lovelace  there');
		expect(r.caret).toBe('hi @Ada Lovelace '.length);
	});
});

describe('liveMentions', () => {
	const ada = { id: 'a', name: 'Ada' };
	const bob = { id: 'b', name: 'Bob Ray' };
	it('keeps a pick whose @name is in the text', () => {
		expect(liveMentions('hi @Ada and @Bob Ray.', [ada, bob])).toEqual([ada, bob]);
	});
	it('drops a pick whose name was deleted or edited', () => {
		expect(liveMentions('hi Ada', [ada])).toEqual([]);
		expect(liveMentions('hi @Adam', [ada])).toEqual([]);
		expect(liveMentions('hi @Ad', [ada])).toEqual([]);
	});
	it('needs the @ at a word start: an email is not a mention', () => {
		expect(liveMentions('x@Ada', [ada])).toEqual([]);
	});
	it('counts a person once and caps at MAX_MENTIONS', () => {
		expect(liveMentions('@Ada @Ada', [ada, ada])).toEqual([ada]);
		const many = Array.from({ length: 25 }, (_, i) => ({ id: `i${i}`, name: `N${i}x` }));
		const text = many.map((m) => `@${m.name}`).join(' ');
		expect(liveMentions(text, many)).toHaveLength(MAX_MENTIONS);
	});
	it('does not keep a short pick when a longer known name stands at the same @', () => {
		const ann = { id: 'a', name: 'Ann' };
		expect(liveMentions('@Ann Lee hi', [ann], ['Ann Lee'])).toEqual([]);
		expect(liveMentions('@Ann Lee hi', [ann], [])).toEqual([ann]);
		expect(liveMentions('@Ann and @Ann Lee', [ann], ['Ann Lee'])).toEqual([ann]);
		const lee = { id: 'l', name: 'Ann Lee' };
		expect(liveMentions('@Ann Lee hi', [ann, lee], ['Ann Lee'])).toEqual([lee]);
	});
	it('does not keep a pick whose name runs on through a dot, a hyphen or an apostrophe into more name', () => {
		const ann = { id: 'a', name: 'Ann' };
		expect(liveMentions('@Ann.Lee', [ann])).toEqual([]);
		expect(liveMentions('@Ann-Marie', [ann])).toEqual([]);
		expect(liveMentions("@Ann's turn", [ann])).toEqual([]);
		expect(liveMentions('@Ann. Next', [ann])).toEqual([ann]);
		expect(liveMentions('@Ann.', [ann])).toEqual([ann]);
		expect(liveMentions('@Ann! (@Ann)', [ann])).toEqual([ann]);
	});
	it('takes a name with a dot in it whole', () => {
		const j = { id: 'j', name: 'J. Smith' };
		expect(liveMentions('@J. Smith, hi', [j])).toEqual([j]);
	});
	it('takes a name at the end of the text and before punctuation', () => {
		expect(liveMentions('@Ada', [ada])).toEqual([ada]);
		expect(liveMentions('@Ada, hello', [ada])).toEqual([ada]);
	});
});

describe('addPick', () => {
	it('keeps a person once, with the newest name', () => {
		expect(addPick([{ id: 'a', name: 'Ada' }], { id: 'a', name: 'Ada L' })).toEqual([{ id: 'a', name: 'Ada L' }]);
	});
});

describe('markMentions', () => {
	it('wraps @name in text', () => {
		expect(markMentions('<p>hi @Ada, ok</p>', ['Ada'])).toBe('<p>hi <span class="mention">@Ada</span>, ok</p>');
	});
	it('takes the longest name first, and not a longer word', () => {
		expect(markMentions('<p>@Ada Lovelace</p>', ['Ada', 'Ada Lovelace'])).toBe('<p><span class="mention">@Ada Lovelace</span></p>');
		expect(markMentions('<p>@Adam</p>', ['Ada'])).toBe('<p>@Adam</p>');
	});
	it('needs a word start: an email is left alone', () => {
		expect(markMentions('<p>x@Ada</p>', ['Ada'])).toBe('<p>x@Ada</p>');
	});
	it('leaves code, pre and links alone, and never touches a tag', () => {
		expect(markMentions('<p><code>@Ada</code> <a href="/@Ada">@Ada</a></p>', ['Ada'])).toBe('<p><code>@Ada</code> <a href="/@Ada">@Ada</a></p>');
		expect(markMentions('<pre><code>@Ada</code></pre><p>@Ada</p>', ['Ada'])).toBe('<pre><code>@Ada</code></pre><p><span class="mention">@Ada</span></p>');
	});
	it('chips a name with a quote, written raw by the sanitiser or as &quot; by the fallback', () => {
		expect(markMentions('<p>hi @Ann "Bo" Lee</p>', ['Ann "Bo" Lee'])).toBe('<p>hi <span class="mention">@Ann "Bo" Lee</span></p>');
		expect(markMentions('<p>hi @Ann &quot;Bo&quot; Lee</p>', ['Ann "Bo" Lee'])).toBe('<p>hi <span class="mention">@Ann &quot;Bo&quot; Lee</span></p>');
	});
	it('matches the escaped name', () => {
		expect(markMentions('<p>@A&amp;B</p>', ['A&B'])).toBe('<p><span class="mention">@A&amp;B</span></p>');
	});
	it('is the identity with no names', () => {
		expect(markMentions('<p>@Ada</p>', [])).toBe('<p>@Ada</p>');
		expect(markMentions('<p>@Ada</p>', ['  '])).toBe('<p>@Ada</p>');
	});
});

describe('mentionFailure', () => {
	const sent = [{ id: 'a', name: 'Ada' }, { id: 'b', name: 'Bea' }];
	const bad = (status: number, errors?: unknown[]) => new ApiError(status, 'POST x', { title: 't', status, errors } as never);
	it('names the person a 422 refused, by the index it reports', () => {
		expect(mentionFailure(bad(422, [{ location: 'body.mentions', message: 'm', value: 1 }]), sent)).toBe("Bea can't be mentioned here.");
	});
	it('falls back to a general line when the index tells nothing', () => {
		expect(mentionFailure(bad(422, [{ location: 'body.mentions', message: 'm' }]), sent)).toBe("A mention couldn't be sent; remove it and try again.");
		expect(mentionFailure(bad(422, [{ location: 'body.mentions', message: 'm', value: 9 }]), sent)).toBe("A mention couldn't be sent; remove it and try again.");
	});
	it('says a 403 with mentions is about mentioning, and ignores other refusals and sends with none', () => {
		expect(mentionFailure(bad(403), sent)).toBe("You can't mention people in this session.");
		expect(mentionFailure(bad(403), [])).toBeNull();
		expect(mentionFailure(bad(422, [{ location: 'body.temperature', message: 'x' }]), sent)).toBeNull();
		expect(mentionFailure(bad(409), sent)).toBeNull();
		expect(mentionFailure(new Error('x'), sent)).toBeNull();
	});
});
