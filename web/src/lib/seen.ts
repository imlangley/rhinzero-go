/** Runs `next` when the node comes near the screen, so a long list keeps loading while it is scrolled. */
export const near = (next: () => unknown) => (node: Element) => {
  const seen = new IntersectionObserver((e) => e[0]?.isIntersecting && void next(), { rootMargin: '400px' });
  seen.observe(node);
  return () => seen.disconnect();
};
