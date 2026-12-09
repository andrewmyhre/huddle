import { CARD_W, type Point, type Rect } from '$lib/workflowCanvas';
import type { GroupColor } from '$lib/api/workflowGroups';

/**
 * The visual step groups of the workflow canvas (IMM-3170, ADR 0005 section 4.4). A group stores no geometry: its
 * box is the bounding box of its member cards plus padding, so it cannot disagree with them. Whether a group is
 * collapsed is a view preference kept in this browser, as the Start node's place is. Pure functions, so they are
 * tested without a canvas. Units are world pixels.
 */

/** The names the server accepts, in the order a picker lists them. */
export const GROUP_COLORS: readonly GroupColor[] = ['gray', 'blue', 'green', 'amber', 'red', 'purple', 'teal', 'pink'];

/** The colour of a new group. */
export const DEFAULT_GROUP_COLOR: GroupColor = GROUP_COLORS[0];

/** The clear space between a member card and its group's box, and the head (label row) above the members. */
export const GROUP_PAD = 24;
export const GROUP_HEAD = 40;
/** A collapsed group is one box of this size, put where its expanded box starts. */
export const COLLAPSED_W = CARD_W;
export const COLLAPSED_H = 64;

/** The node id of a group on the canvas. A step id is a uuid, so it cannot clash. */
export const groupNodeID = (id: string) => `group:${id}`;
export const isGroupNodeID = (id: string) => id.startsWith('group:');

/** The box around member rectangles: null for a group with no members (nothing to draw). */
export function groupBox(members: Rect[]): Rect | null {
	if (members.length === 0) return null;
	const x0 = Math.min(...members.map((r) => r.x));
	const y0 = Math.min(...members.map((r) => r.y));
	const x1 = Math.max(...members.map((r) => r.x + r.w));
	const y1 = Math.max(...members.map((r) => r.y + r.h));
	return { x: x0 - GROUP_PAD, y: y0 - GROUP_PAD - GROUP_HEAD, w: x1 - x0 + GROUP_PAD * 2, h: y1 - y0 + GROUP_PAD * 2 + GROUP_HEAD };
}

/** The one box a collapsed group is drawn as: at the top left of its expanded box. */
export const collapsedBox = (expanded: Rect): Rect => ({ x: expanded.x, y: expanded.y, w: COLLAPSED_W, h: COLLAPSED_H });

const inside = (p: Point, r: Rect) => p.x >= r.x && p.x <= r.x + r.w && p.y >= r.y && p.y <= r.y + r.h;

export interface GroupMembers {
	id: string;
	/** The rectangles of the group's members that are not the step being placed. */
	others: Rect[];
}

/**
 * Where a card dropped at `center` belongs, given the groups drawn expanded (the others' boxes, so the box of the
 * group the card came from has shrunk back around the rest, which is what lets a card be dragged out). `change` is
 * false when the card stays as it is. A group left with no other member has no box to drop out of, so a card alone in
 * its group stays there unless dropped into another group.
 */
export function regroup(center: Point, current: string | null, groups: GroupMembers[]): { change: boolean; group: string | null } {
	let best: { id: string; area: number } | null = null;
	for (const g of groups) {
		const box = groupBox(g.others);
		if (!box || !inside(center, box)) continue;
		const area = box.w * box.h;
		if (!best || area < best.area) best = { id: g.id, area };
	}
	if (best) return { change: best.id !== current, group: best.id };
	if (current && !groups.some((g) => g.id === current && g.others.length === 0) && groups.some((g) => g.id === current)) return { change: true, group: null };
	return { change: false, group: current };
}

// ---- what is collapsed, kept in this browser ---------------------------------------------------------------------

export const collapsedKey = (workflowID: string) => `huddle.workflow-groups-collapsed.${workflowID}`;

export function loadCollapsed(workflowID: string): Set<string> {
	try {
		const v = JSON.parse(localStorage.getItem(collapsedKey(workflowID)) ?? '[]');
		return new Set(Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : []);
	} catch {
		return new Set();
	}
}

export function saveCollapsed(workflowID: string, ids: Set<string>) {
	try {
		if (ids.size === 0) localStorage.removeItem(collapsedKey(workflowID));
		else localStorage.setItem(collapsedKey(workflowID), JSON.stringify([...ids]));
	} catch {
		/* storage is full or blocked: the choice is kept for this visit only */
	}
}
