<script lang="ts">
  import { param } from '../../lib/router.svelte.ts';
  import Page from '../../ui/Page.svelte';
  import Tabs from '../../ui/Tabs.svelte';
  import Audio from './Audio.svelte';
  import Balasan from './Balasan.svelte';
  import Kata from './Kata.svelte';
  import MenuBot from './MenuBot.svelte';
  import Stiker from './Stiker.svelte';

  const parts = { '': Stiker, balasan: Balasan, kata: Kata, audio: Audio, menu: MenuBot };
  const Part = $derived(parts[param('bagian') as keyof typeof parts] ?? Stiker);
</script>

<Page title="Konten" wide>
  <Tabs label="Bagian konten" tabs={[['', 'Stiker'], ['balasan', 'Balasan otomatis'], ['kata', 'Kata terlarang'], ['audio', 'Audio sambutan'], ['menu', 'Menu bot']]} />
  <Part />
</Page>
