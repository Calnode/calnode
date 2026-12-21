<script lang="ts">
	import { onMount } from 'svelte';
	import { api } from '$lib/api';
	import { t, tr, trp, locale } from '$lib/i18n';
	import { Button } from '$lib/components/ui/button';
	import { Input } from '$lib/components/ui/input';
	import { Label } from '$lib/components/ui/label';
	import { Badge } from '$lib/components/ui/badge';
	import * as Dialog from '$lib/components/ui/dialog';
	import { toast } from 'svelte-sonner';
	import { createAsyncFlag } from '$lib/async-action.svelte';

	type Status = {
		available: boolean;
		enabled: boolean;
		recovery_codes_left: number;
		password_required: boolean;
	};
	type Setup = { secret: string; otpauth_url: string; qr: string };

	let status = $state<Status | null>(null);
	let open = $state(false);
	// The dialog walks confirm -> scan -> codes when turning on, and is one step to turn off.
	let step = $state<'confirm' | 'scan' | 'codes' | 'disable'>('confirm');
	let password = $state('');
	let code = $state('');
	let setup = $state<Setup | null>(null);
	let recoveryCodes = $state<string[]>([]);
	let error = $state('');
	const busyFlag = createAsyncFlag();

	async function load() {
		try {
			status = await api.get<Status>('/v1/users/me/totp');
		} catch {
			toast.error(tr('settings.profile.totp.error.load'));
		}
	}
	onMount(load);

	function start(next: 'confirm' | 'disable') {
		step = next;
		password = '';
		code = '';
		setup = null;
		recoveryCodes = [];
		error = '';
		open = true;
	}

	// The server's messages are English, so the cases a person can act on are
	// worded here by status.
	function message(e: unknown, badRequest: string): string {
		const status = (e as { status?: number }).status;
		if (status === 400) return badRequest;
		if (status === 403) return tr('settings.profile.totp.error.signInAgain');
		if (status === 429) return tr('settings.profile.totp.error.tooMany');
		return tr('settings.profile.totp.error.generic');
	}

	async function run(badRequest: () => string, action: () => Promise<void>) {
		error = '';
		await busyFlag.run(async () => {
			try {
				await action();
			} catch (e) {
				error = message(e, badRequest());
			}
		}, tr('settings.profile.totp.error.generic'));
	}

	function beginSetup() {
		return run(
			() => tr('settings.profile.totp.error.password'),
			async () => {
				setup = await api.post<Setup>('/v1/users/me/totp/setup', { password });
				password = '';
				step = 'scan';
			}
		);
	}

	function enable() {
		return run(
			() => tr('settings.profile.totp.error.code'),
			async () => {
				const res = await api.post<{ recovery_codes: string[] }>('/v1/users/me/totp/enable', {
					code
				});
				recoveryCodes = res.recovery_codes;
				setup = null;
				step = 'codes';
				await load();
			}
		);
	}

	function disable() {
		return run(
			() => tr('settings.profile.totp.error.code'),
			async () => {
				await api.post('/v1/users/me/totp/disable', { code });
				open = false;
				await load();
				toast.success(tr('settings.profile.totp.toast.disabled'));
			}
		);
	}

	async function copyCodes() {
		try {
			await navigator.clipboard.writeText(recoveryCodes.join('\n'));
			toast.success(tr('common.copied'));
		} catch {
			toast.error(tr('common.copyClipboardError'));
		}
	}
</script>

{#if status?.available}
	<div class="max-w-lg rounded-lg border bg-card p-6">
		<div class="mb-2 flex items-center justify-between gap-3">
			<h2 class="text-sm font-semibold">{$t('settings.profile.totp.title')}</h2>
			<Badge variant={status.enabled ? 'default' : 'secondary'}>
				{status.enabled ? $t('settings.profile.totp.on') : $t('settings.profile.totp.off')}
			</Badge>
		</div>
		<p class="text-xs text-muted-foreground">{$t('settings.profile.totp.description')}</p>
		{#if status.enabled}
			<p class="mt-2 text-xs text-muted-foreground">
				<!-- Reading $locale re-renders the plural when the language is switched on this page. -->
				{$locale && trp('settings.profile.totp.codesLeft', status.recovery_codes_left)}
			</p>
			<Button type="button" variant="outline" class="mt-4" onclick={() => start('disable')}>
				{$t('settings.profile.totp.turnOff')}
			</Button>
		{:else}
			<Button type="button" variant="outline" class="mt-4" onclick={() => start('confirm')}>
				{$t('settings.profile.totp.setUp')}
			</Button>
		{/if}
	</div>
{/if}

<Dialog.Root bind:open>
	<Dialog.Content class="max-h-[90vh] max-w-md overflow-y-auto">
		{#if step === 'confirm'}
			<form onsubmit={(e) => { e.preventDefault(); beginSetup(); }} class="space-y-4">
				<Dialog.Header>
					<Dialog.Title>{$t('settings.profile.totp.setUp')}</Dialog.Title>
					<Dialog.Description>{$t('settings.profile.totp.confirmDescription')}</Dialog.Description>
				</Dialog.Header>
				{#if status?.password_required}
					<div class="space-y-1.5">
						<Label for="totp-password">{$t('settings.profile.totp.password')}</Label>
						<Input id="totp-password" type="password" autocomplete="current-password" bind:value={password} required />
					</div>
				{/if}
				{#if error}<p class="text-sm text-destructive" role="alert">{error}</p>{/if}
				<Dialog.Footer>
					<Button type="button" variant="outline" onclick={() => (open = false)}>{$t('common.cancel')}</Button>
					<Button type="submit" disabled={busyFlag.active}>{$t('settings.profile.totp.continue')}</Button>
				</Dialog.Footer>
			</form>
		{:else if step === 'scan' && setup}
			<form onsubmit={(e) => { e.preventDefault(); enable(); }} class="space-y-4">
				<Dialog.Header>
					<Dialog.Title>{$t('settings.profile.totp.scanTitle')}</Dialog.Title>
					<Dialog.Description>{$t('settings.profile.totp.scanDescription')}</Dialog.Description>
				</Dialog.Header>
				<!-- White behind the code in every theme: scanners need the contrast. -->
				<img src={setup.qr} alt={$t('settings.profile.totp.qrAlt')} class="mx-auto size-48 rounded-md bg-white" />
				<div class="space-y-1">
					<p class="text-xs text-muted-foreground">{$t('settings.profile.totp.manual')}</p>
					<p class="rounded-md bg-muted px-3 py-2 font-mono text-xs break-all select-all">{setup.secret}</p>
				</div>
				<div class="space-y-1.5">
					<Label for="totp-code">{$t('settings.profile.totp.code')}</Label>
					<Input id="totp-code" inputmode="numeric" autocomplete="one-time-code" bind:value={code} required />
				</div>
				{#if error}<p class="text-sm text-destructive" role="alert">{error}</p>{/if}
				<Dialog.Footer>
					<Button type="button" variant="outline" onclick={() => (open = false)}>{$t('common.cancel')}</Button>
					<Button type="submit" disabled={busyFlag.active}>{$t('settings.profile.totp.activate')}</Button>
				</Dialog.Footer>
			</form>
		{:else if step === 'codes'}
			<div class="space-y-4">
				<Dialog.Header>
					<Dialog.Title>{$t('settings.profile.totp.codesTitle')}</Dialog.Title>
					<Dialog.Description>{$t('settings.profile.totp.codesDescription')}</Dialog.Description>
				</Dialog.Header>
				<ul class="grid grid-cols-2 gap-2 rounded-md bg-muted px-3 py-3 font-mono text-sm select-all">
					{#each recoveryCodes as recovery}
						<li>{recovery}</li>
					{/each}
				</ul>
				<Dialog.Footer>
					<Button type="button" variant="outline" onclick={copyCodes}>{$t('common.copy')}</Button>
					<Button type="button" onclick={() => (open = false)}>{$t('settings.profile.totp.saved')}</Button>
				</Dialog.Footer>
			</div>
		{:else if step === 'disable'}
			<form onsubmit={(e) => { e.preventDefault(); disable(); }} class="space-y-4">
				<Dialog.Header>
					<Dialog.Title>{$t('settings.profile.totp.turnOff')}</Dialog.Title>
					<Dialog.Description>{$t('settings.profile.totp.disableDescription')}</Dialog.Description>
				</Dialog.Header>
				<div class="space-y-1.5">
					<Label for="totp-disable-code">{$t('settings.profile.totp.codeOrRecovery')}</Label>
					<Input id="totp-disable-code" autocomplete="one-time-code" bind:value={code} required />
				</div>
				{#if error}<p class="text-sm text-destructive" role="alert">{error}</p>{/if}
				<Dialog.Footer>
					<Button type="button" variant="outline" onclick={() => (open = false)}>{$t('common.cancel')}</Button>
					<Button type="submit" variant="destructive" disabled={busyFlag.active}>{$t('settings.profile.totp.turnOff')}</Button>
				</Dialog.Footer>
			</form>
		{/if}
	</Dialog.Content>
</Dialog.Root>
