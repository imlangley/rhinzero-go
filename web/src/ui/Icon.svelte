<script lang="ts" module>
  const paths = {
    home: 'M4 11.5 12 5l8 6.5M6 10v9h4.5v-5h3v5H18v-9',
    user: 'M12 12a3.75 3.75 0 1 0 0-7.5 3.75 3.75 0 0 0 0 7.5ZM5 19.5c.7-3 3.4-4.75 7-4.75s6.3 1.75 7 4.75',
    group: 'M9 11.5A3.25 3.25 0 1 0 9 5a3.25 3.25 0 0 0 0 6.5ZM3 18.5c.6-2.7 2.9-4.25 6-4.25s5.4 1.55 6 4.25M15.5 5.3a3.1 3.1 0 0 1 0 5.9M17.6 14.6c1.8.6 3 1.9 3.4 3.9',
    content: 'M19.5 13.5V6A1.5 1.5 0 0 0 18 4.5H6A1.5 1.5 0 0 0 4.5 6v12A1.5 1.5 0 0 0 6 19.5h7.5l6-6ZM13.5 19.5V15a1.5 1.5 0 0 1 1.5-1.5h4.5',
    cast: 'M4.5 10v4h3l7 4V6l-7 4h-3ZM18 9.5a4 4 0 0 1 0 5M8 14.2l1 4.8h2',
    ai: 'M12 4.5 13.8 10l5.7 2-5.7 2L12 19.5 10.2 14l-5.7-2 5.7-2L12 4.5Z',
    system: 'M4.5 7.5h8M16.5 7.5h3M4.5 16.5h3M11.5 16.5h8M14.5 9.75a2.25 2.25 0 1 0 0-4.5 2.25 2.25 0 0 0 0 4.5ZM9.5 18.75a2.25 2.25 0 1 0 0-4.5 2.25 2.25 0 0 0 0 4.5Z',
    more: 'M5 12h.01M12 12h.01M19 12h.01',
    chart: 'M5 19.5V12M12 19.5v-15M19 19.5V9',
    search: 'M10.75 17a6.25 6.25 0 1 0 0-12.5 6.25 6.25 0 0 0 0 12.5ZM15.3 15.3l4.2 4.2',
    close: 'm6 6 12 12M18 6 6 18',
    back: 'M19 12H5.5M11 6l-6 6 6 6',
    next: 'm9.5 6 6 6-6 6',
    down: 'm6 9.5 6 6 6-6',
    check: 'm5 12.5 4.5 4.5L19 7.5',
    alert: 'M12 9v4.5M12 16.75h.01M10.6 4.9 3.4 17.3a1.6 1.6 0 0 0 1.4 2.4h14.4a1.6 1.6 0 0 0 1.4-2.4L13.4 4.9a1.6 1.6 0 0 0-2.8 0Z',
    wait: 'M12 7.5V12l3 2M12 20a8 8 0 1 0 0-16 8 8 0 0 0 0 16Z',
    trash: 'M5 7h14M10 7V4.75h4V7M7 7l.8 12.25h8.4L17 7M10.5 10.5v5M13.5 10.5v5',
    play: 'M8 5.5v13l10.5-6.5L8 5.5Z',
    stop: 'M7 7h10v10H7z',
    save: 'M12 4.5v10M7.5 10.5 12 15l4.5-4.5M5 19.5h14',
    upload: 'M12 15.5v-10M7.5 9.5 12 5l4.5 4.5M5 19.5h14',
    reload: 'M19 12a7 7 0 1 1-2.2-5.1M19 4.5v4h-4',
    plus: 'M12 5v14M5 12h14',
    edit: 'm5 19 .8-3.6L15.9 5.3a1.6 1.6 0 0 1 2.2 0l.6.6a1.6 1.6 0 0 1 0 2.2L8.6 18.2 5 19Z',
    out: 'M14 5h4.5v14H14M4.5 12h10M10.5 8l4 4-4 4',
  };
  export type IconName = keyof typeof paths;
</script>

<script lang="ts">
  let { name, size = 20 }: { name: IconName; size?: number } = $props();
</script>

<svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width={name === 'more' ? 3 : 1.75} stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" class="shrink-0"><path d={paths[name]} /></svg>
