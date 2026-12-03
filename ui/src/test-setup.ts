import { setSharedListingFeed } from '$lib/listingFeed';
import { tickFeed } from '$lib/testing/tickFeed';

// A page that opens the listing stream must not reach for the network in a test. The lists' tests were written for a
// 2.5 s poll, so their feed signals on that clock (lib/testing/tickFeed.ts). The tests of the stream give their own
// fake EventSource.
setSharedListingFeed(tickFeed);
