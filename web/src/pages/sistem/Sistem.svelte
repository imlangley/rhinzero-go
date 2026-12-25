<script lang="ts">
  import { menu } from './menu.ts';
  import Icon from '../../ui/Icon.svelte';
  import Page from '../../ui/Page.svelte';
  import Restart from '../../ui/Restart.svelte';

</script>

<Page title="Sistem">
  <ul class="rows">
    {#each menu as m (m.path)}
      <li><a class="row" href={m.path}><span class="min-w-0 grow"><span class="block font-medium">{m.name}</span><span class="block text-soft">{m.about}</span></span><Icon name="next" /></a></li>
    {/each}
  </ul>
  <section class="mt-8" aria-labelledby="restart">
    <h2 id="restart">Restart bot</h2>
    <p class="mb-3 text-soft">Untuk memakai setelan yang baru berlaku setelah restart. Paling banyak 2 kali dalam 10 menit.</p>
    <Restart />
  </section>
</Page>
