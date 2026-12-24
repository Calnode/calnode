<script lang="ts">
	import { onMount } from 'svelte';
	import { api, type User, type EmailProvider, type EmailSettings } from '$lib/api';
	import { currentUser } from '$lib/stores';
	import { Button } from '$lib/components/ui/button';
	import { Input } from '$lib/components/ui/input';
	import { Label } from '$lib/components/ui/label';
	import * as Select from '$lib/components/ui/select';
	import { Switch } from '$lib/components/ui/switch';
	import { toast } from 'svelte-sonner';
	import { saveOnCmdS } from '$lib/save-shortcut';
	import { createAsyncFlag } from '$lib/async-action.svelte';
	import { t, tr } from '$lib/i18n';

	const loadingFlag = createAsyncFlag(true);
	const savingFlag = createAsyncFlag();
	const testingFlag = createAsyncFlag();

	let emailSettings = $state<EmailSettings | null>(null);
	let smtpHost = $state('');
	let smtpPort = $state('587');
	let smtpUser = $state('');
	let smtpPass = $state('');
	let smtpTLS = $state(false);
	let smtpStartTLS = $state(true);
	let emailFrom = $state('');
	let emailFromName = $state('Calnode');
	// 'smtp', 'resend' or the id of one of the server's email_providers.
	let apiProvider = $state('smtp');
	// Send over SMTP what the chosen service fails to send.
	let smtpFallback = $state(false);
	let apiKey = $state('');
	let apiSecret = $state('');
	let apiAccount = $state('');
	let apiUrl = $state('');
	let resendApiKey = $state('');
	// Distinct from "the field is blank": blank means keep the stored key, this means
	// deliberately remove it.
	let clearResendKey = $state(false);
	// RSVP tracking for invites Calnode sends itself. On means an RSVP address is stored.
	let rsvpOn = $state(false);
	let rsvpAddress = $state('');
	let imapHost = $state('');
	let imapUser = $state('');
	let imapPass = $state('');
	const mailboxFlag = createAsyncFlag();
	let webhookSecret = $state('');
	let clearWebhookSecret = $state(false);
	// Automatic webhook setup in Resend; its error, when it fails, opens the manual steps.
	let settingUpWebhook = $state(false);
	let webhookSetupError = $state('');
	let showManualWebhook = $state(false);

	let userEmail = $state('');

	// Resend is listed with the others here. The server keeps its key in a field of its own.
	const RESEND: EmailProvider = {
		id: 'resend', name: 'Resend', default_url: '', alternate_urls: null,
		needs_secret: false, account_field: '', plain_invites: false, receives: 'resend',
	};
	const services = $derived(
		[RESEND, ...(emailSettings?.email_providers ?? [])].sort((a, b) => a.name.localeCompare(b.name)),
	);
	const service = $derived(services.find((p) => p.id === apiProvider)); // undefined for SMTP
	const isResend = $derived(apiProvider === 'resend');
	// Stored credentials belong to the saved service only; the server drops them on a switch.
	const isSavedService = $derived(apiProvider === emailSettings?.email_provider);
	const accountLabels = {
		region: 'settings.email.api.region',
		domain: 'settings.email.api.domain',
		project_id: 'settings.email.api.projectId',
	} as const;

	// How answers reach Calnode with the choice above, like rsvpRoute on the server: through
	// the service if it can receive, else from the mailbox that belongs to SMTP.
	const rsvpVia = $derived(service ? service.receives || (smtpFallback ? 'mailbox' : '') : 'mailbox');
	const ownMailServer = $derived(service?.receives === 'mailbox');
	const imapHostHint = $derived(
		(ownMailServer ? URL.parse(apiUrl)?.hostname : smtpHost.replace(/^smtp\./i, 'imap.')) || 'imap.example.com',
	);
	// The server checks the mailbox with what is stored, so not while something else is on screen.
	const mailboxSaved = $derived(
		!!emailSettings && !imapPass && !smtpPass && apiProvider === savedService(emailSettings) &&
			imapHost.trim() === emailSettings.rsvp_imap_host && imapUser.trim() === emailSettings.rsvp_imap_user &&
			smtpHost === emailSettings.smtp_host && smtpUser === emailSettings.smtp_user &&
			apiUrl === emailSettings.email_api_url && smtpFallback === emailSettings.email_smtp_fallback &&
			rsvpAddress.trim() === emailSettings.rsvp_address,
	);
	const rsvpParts = $derived((rsvpAddress.trim() || 'rsvp@example.com').split('@'));
	const inboundUrl = $derived(emailSettings?.rsvp_inbound_urls[apiProvider] ?? '');
	const inboundSteps: Record<string, Parameters<typeof tr>[0]> = {
		ses: 'settings.email.rsvp.inbound.steps.ses',
		lettermint: 'settings.email.rsvp.inbound.steps.lettermint',
		mailersend: 'settings.email.rsvp.inbound.steps.mailersend',
		mailgun: 'settings.email.rsvp.inbound.steps.mailgun',
		postal: 'settings.email.rsvp.inbound.steps.postal',
		postmark: 'settings.email.rsvp.inbound.steps.postmark',
		sendgrid: 'settings.email.rsvp.inbound.steps.sendgrid',
	};

	function chooseService(id: string) {
		apiProvider = id;
		resendApiKey = '';
		clearResendKey = false;
		apiKey = '';
		apiSecret = '';
		const saved = emailSettings?.email_provider === id;
		apiAccount = saved ? emailSettings!.email_api_account : '';
		apiUrl = saved ? emailSettings!.email_api_url : '';
	}

	// Installs from before the choice existed store none; show what the server uses for them.
	function savedService(s: EmailSettings) {
		return s.email_provider || (s.transport === 'resend_api' ? 'resend' : 'smtp');
	}

	onMount(() => loadingFlag.run(async () => {
		const [me, email] = await Promise.all([
			api.get<User>('/v1/users/me'),
			api.get<EmailSettings>('/v1/settings/email'),
		]);
		userEmail = me.email;
		emailSettings = email;
		smtpHost = email.smtp_host;
		smtpPort = email.smtp_port || '587';
		smtpUser = email.smtp_user;
		smtpTLS = email.smtp_tls;
		smtpStartTLS = email.smtp_starttls;
		emailFrom = email.email_from;
		emailFromName = email.email_from_name || 'Calnode';
		rsvpAddress = email.rsvp_address ?? '';
		rsvpOn = !!rsvpAddress;
		imapHost = email.rsvp_imap_host;
		imapUser = email.rsvp_imap_user;
		smtpFallback = email.email_smtp_fallback;
		chooseService(savedService(email));
	}, tr('settings.email.error.load')));

	async function save() {
		if (rsvpOn && rsvpVia && !rsvpAddress.trim()) {
			toast.error(tr('settings.email.error.rsvpAddress'));
			document.getElementById('rsvp-address')?.focus();
			return;
		}
		// A save that removes the secret is the admin turning RSVP tracking off; it must not
		// immediately set the webhook back up below.
		const removingSecret = clearWebhookSecret;
		let saved = false;
		await savingFlag.run(async () => {
			const body: Record<string, unknown> = {
				smtp_host: smtpHost, smtp_port: smtpPort, smtp_user: smtpUser,
				smtp_tls: smtpTLS, smtp_starttls: smtpStartTLS,
				email_from: emailFrom, email_from_name: emailFromName,
				email_provider: apiProvider, email_api_account: apiAccount, email_api_url: apiUrl,
				email_smtp_fallback: !!service && smtpFallback,
			};
			if (apiKey) body.email_api_key = apiKey;
			if (apiSecret) body.email_api_secret = apiSecret;
			if (smtpPass) body.smtp_pass = smtpPass;
			// Omit the key entirely to keep the stored one; send "" only to clear it.
			if (resendApiKey) body.resend_api_key = resendApiKey;
			else if (clearResendKey) body.resend_api_key = '';
			body.rsvp_address = rsvpOn ? rsvpAddress.trim() : '';
			body.rsvp_imap_host = imapHost;
			body.rsvp_imap_user = imapUser;
			if (imapPass) body.rsvp_imap_pass = imapPass;
			// Like the API key: omit to keep the stored secret.
			if (webhookSecret) body.resend_webhook_secret = webhookSecret.trim();
			else if (clearWebhookSecret) body.resend_webhook_secret = '';
			emailSettings = await api.patch<EmailSettings>('/v1/settings/email', body);
			chooseService(savedService(emailSettings));
			smtpFallback = emailSettings.email_smtp_fallback;
			smtpPass = '';
			imapPass = '';
			saved = true;
			webhookSecret = '';
			clearWebhookSecret = false;
			if (emailSettings.resend_webhook_secret_set) {
				webhookSetupError = '';
				showManualWebhook = false;
			}
			toast.success(tr('settings.email.toast.saved'));
		}, tr('settings.email.error.save'));
		const s = emailSettings;
		if (!saved || !s?.rsvp_address) return;
		// RSVP tracking over a mailbox is on once the server has opened it.
		if (rsvpVia === 'mailbox') return checkMailbox();
		// First time RSVP tracking has everything but the webhook: try to set that up too,
		// so the admin only falls back to the manual steps when Resend says no.
		if (isResend && !removingSecret && s.resend_api_key_set && !s.resend_webhook_secret_set) {
			await setupWebhook();
		}
	}

	async function checkMailbox() {
		await mailboxFlag.run(async () => {
			await api.post('/v1/settings/email/rsvp-mailbox');
			emailSettings = await api.get<EmailSettings>('/v1/settings/email');
			toast.success(tr('settings.email.toast.mailboxOpened'));
		}, tr('settings.email.error.mailbox'));
	}

	async function setupWebhook() {
		settingUpWebhook = true;
		webhookSetupError = '';
		try {
			const res = await api.post<{ created: boolean }>('/v1/settings/email/rsvp-webhook');
			emailSettings = await api.get<EmailSettings>('/v1/settings/email');
			showManualWebhook = false;
			toast.success(res.created ? tr('settings.email.toast.webhookCreated') : tr('settings.email.toast.webhookExisting'));
		} catch (e: any) {
			webhookSetupError = e.message || tr('settings.email.error.webhook');
			showManualWebhook = true;
		} finally {
			settingUpWebhook = false;
		}
	}

	async function test() {
		await testingFlag.run(async () => {
			try {
				const res = await api.post<{ fallback_sent: boolean }>('/v1/settings/email/test');
				toast.success(tr(res.fallback_sent ? 'settings.email.toast.testSentBoth' : 'settings.email.toast.testSent', { email: userEmail }));
			} catch (e: any) {
				if (e.message?.startsWith('Email is not configured')) {
					throw new Error(tr('settings.email.error.testSaveFirst'));
				}
				throw e;
			}
		}, tr('settings.email.error.test'));
	}

	const transportLabel = $derived.by(() => {
		if (!emailSettings?.enabled) return $t('settings.email.transport.none');
		const name = services.find((p) => p.id === savedService(emailSettings!))?.name;
		return name ? $t('settings.email.transport.api', { service: name }) : $t('settings.email.transport.smtp');
	});
</script>

<svelte:window onkeydown={saveOnCmdS(save, () => !savingFlag.active)} />

{#snippet smtpFields()}
	<div class="grid grid-cols-3 gap-3">
		<div class="col-span-2 space-y-1.5">
			<Label for="smtp-host">{$t('settings.email.smtp.host')}</Label>
			<Input id="smtp-host" type="text" placeholder={$t('settings.email.smtp.hostPlaceholder')} bind:value={smtpHost} />
		</div>
		<div class="space-y-1.5">
			<Label for="smtp-port">{$t('settings.email.smtp.port')}</Label>
			<Input id="smtp-port" type="text" placeholder={$t('settings.email.smtp.portPlaceholder')} bind:value={smtpPort} />
		</div>
	</div>

	<div class="grid grid-cols-2 gap-3">
		<div class="space-y-1.5">
			<Label for="smtp-user">{$t('settings.email.smtp.username')}</Label>
			<Input id="smtp-user" type="text" placeholder={$t('settings.email.smtp.usernamePlaceholder')} bind:value={smtpUser} />
		</div>
		<div class="space-y-1.5">
			<Label for="smtp-pass">{$t('settings.email.smtp.password')}</Label>
			<Input id="smtp-pass" type="password"
				placeholder={emailSettings?.smtp_pass_set ? $t('common.storedSecretPlaceholder') : $t('settings.email.smtp.passwordPlaceholder')}
				bind:value={smtpPass} />
			{#if emailSettings?.smtp_pass_set && !smtpPass}
				<p class="text-xs text-muted-foreground">{$t('common.leaveBlankKeep')}</p>
			{/if}
		</div>
	</div>

	<div class="space-y-2 rounded-md border p-3">
		<p class="text-xs font-medium text-muted-foreground">{$t('settings.email.smtp.tlsSection')}</p>
		<div class="flex items-center justify-between gap-4">
			<div>
				<Label for="smtp-starttls" class="cursor-pointer font-normal">{$t('settings.email.smtp.starttls')}</Label>
				<p class="text-xs text-muted-foreground">{$t('settings.email.smtp.starttlsHint')}</p>
			</div>
			<Switch id="smtp-starttls" bind:checked={smtpStartTLS} />
		</div>
		<div class="flex items-center justify-between gap-4">
			<div>
				<Label for="smtp-tls" class="cursor-pointer font-normal">{$t('settings.email.smtp.implicitTls')}</Label>
				<p class="text-xs text-muted-foreground">{$t('settings.email.smtp.implicitTlsHint')}</p>
			</div>
			<Switch id="smtp-tls" bind:checked={smtpTLS} />
		</div>
	</div>
{/snippet}

{#if !$currentUser?.is_admin}
	<p class="text-sm text-muted-foreground">{$t('common.adminRequired')}</p>
{:else}

{#if loadingFlag.active}
	<p class="py-8 text-sm text-muted-foreground">{$t('common.loading')}</p>
{:else}
	<div class="max-w-lg">
		<div class="rounded-lg border bg-card p-6">
			<div class="mb-4 flex items-start justify-between gap-2">
				<div>
					<h2 class="text-sm font-semibold">{$t('settings.email.title')}</h2>
					<p class="mt-0.5 text-xs text-muted-foreground">{$t('settings.email.subtitle')}</p>
				</div>
				{#if emailSettings !== null}
					<span class="flex items-center gap-1.5 rounded-full px-2 py-0.5 text-xs font-medium {emailSettings.enabled ? 'bg-green-50 text-green-700' : 'bg-amber-50 text-amber-700'}">
						<span class="h-1.5 w-1.5 rounded-full {emailSettings.enabled ? 'bg-green-500' : 'bg-amber-400'}"></span>
						{transportLabel}
					</span>
				{/if}
			</div>

			<div class="space-y-4">
				<div class="space-y-1.5">
					<Label for="email-service">{$t('settings.email.api.service')}</Label>
					<Select.Root type="single" value={apiProvider} onValueChange={(v) => { if (v) chooseService(v); }}>
						<Select.Trigger id="email-service" class="w-full">
							{service?.name ?? $t('settings.email.smtp.option')}
						</Select.Trigger>
						<Select.Content>
							<Select.Item value="smtp" label={$t('settings.email.smtp.option')}>{$t('settings.email.smtp.option')}</Select.Item>
							{#each services as p (p.id)}
								<Select.Item value={p.id} label={p.name}>{p.name}</Select.Item>
							{/each}
						</Select.Content>
					</Select.Root>
					<p class="text-xs text-muted-foreground">
						{service ? $t('settings.email.api.serviceHint') : $t('settings.email.smtp.blockedHint')}
					</p>
				</div>

				{#if emailSettings?.email_api_key_set && !isSavedService}
					<p class="rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800">
						{$t('settings.email.api.switchHint')}
					</p>
				{/if}

				{#if emailSettings?.resend_api_key_set && !isResend}
					<div class="flex items-center justify-between gap-2">
						<p class="text-xs {clearResendKey ? 'text-amber-700' : 'text-muted-foreground'}">
							{clearResendKey ? $t('settings.email.resend.willRemove') : $t('settings.email.resend.stored')}
						</p>
						<Button variant="ghost" size="sm" class="h-6 px-2 text-xs"
							onclick={() => (clearResendKey = !clearResendKey)}>
							{clearResendKey ? $t('common.undo') : $t('settings.email.resend.removeKey')}
						</Button>
					</div>
				{/if}

				{#if service}
					<div class="space-y-4 rounded-md border p-3">
						{#if isResend}
							<div class="space-y-1.5">
								<Label for="resend-key">{$t('settings.email.api.key')}</Label>
								<Input id="resend-key" type="password" autocomplete="off"
									placeholder={emailSettings?.resend_api_key_set ? $t('common.storedSecretPlaceholder') : 're_...'}
									bind:value={resendApiKey} />
								{#if emailSettings?.resend_api_key_set && !resendApiKey}
									<p class="text-xs text-muted-foreground">{$t('common.leaveBlankKeep')}</p>
								{/if}
							</div>
						{:else}
						<div class="space-y-1.5">
							<Label for="email-api-key">{service.needs_secret ? $t('settings.email.api.accessKey') : $t('settings.email.api.key')}</Label>
							<Input id="email-api-key" type="password" autocomplete="off"
								placeholder={isSavedService && emailSettings?.email_api_key_set ? $t('common.storedSecretPlaceholder') : ''}
								bind:value={apiKey} />
							{#if isSavedService && emailSettings?.email_api_key_set && !apiKey}
								<p class="text-xs text-muted-foreground">{$t('common.leaveBlankKeep')}</p>
							{/if}
						</div>
						{#if service.needs_secret}
							<div class="space-y-1.5">
								<Label for="email-api-secret">{$t('settings.email.api.secret')}</Label>
								<Input id="email-api-secret" type="password" autocomplete="off"
									placeholder={isSavedService && emailSettings?.email_api_secret_set ? $t('common.storedSecretPlaceholder') : ''}
									bind:value={apiSecret} />
								{#if isSavedService && emailSettings?.email_api_secret_set && !apiSecret}
									<p class="text-xs text-muted-foreground">{$t('common.leaveBlankKeep')}</p>
								{/if}
							</div>
						{/if}
						{#if service.account_field}
							<div class="space-y-1.5">
								<Label for="email-api-account">{$t(accountLabels[service.account_field])}</Label>
								<Input id="email-api-account" type="text"
									placeholder={{ region: 'eu-west-1', domain: 'mg.example.com', project_id: '' }[service.account_field]}
									bind:value={apiAccount} />
							</div>
						{/if}
						<div class="space-y-1.5">
							<Label for="email-api-url">{service.default_url ? $t('settings.email.api.urlOptional') : $t('settings.email.api.url')}</Label>
							<Input id="email-api-url" type="url" placeholder={service.default_url.replace('{account}', apiAccount || 'eu-west-1') || 'https://mail.example.com'} bind:value={apiUrl} />
							{#if service.alternate_urls?.length}
								<p class="text-xs text-muted-foreground">{$t('settings.email.api.alternateUrls', { urls: service.alternate_urls.join(', ') })}</p>
							{/if}
						</div>
						{/if}
						{#if service.plain_invites}
							<p class="rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800">
								{$t('settings.email.api.plainInvites', { service: service.name })}
							</p>
						{/if}
					</div>
				{/if}

				{#if !service}{@render smtpFields()}{/if}

				<div class="grid grid-cols-2 gap-3">
					<div class="space-y-1.5">
						<Label for="email-from">{$t('settings.email.smtp.fromAddress')}</Label>
						<Input id="email-from" type="email" placeholder={$t('settings.email.smtp.fromAddressPlaceholder')} bind:value={emailFrom} />
					</div>
					<div class="space-y-1.5">
						<Label for="email-from-name">{$t('settings.email.smtp.fromName')}</Label>
						<Input id="email-from-name" type="text" placeholder={$t('settings.email.smtp.fromNamePlaceholder')} bind:value={emailFromName} />
					</div>
				</div>

				{#if service}
					<div class="space-y-4 rounded-md border p-3">
						<div class="flex items-center justify-between gap-4">
							<div>
								<Label for="smtp-fallback" class="cursor-pointer font-normal">{$t('settings.email.fallback.label')}</Label>
								<p class="text-xs text-muted-foreground">{$t('settings.email.fallback.hint', { service: service.name })}</p>
							</div>
							<Switch id="smtp-fallback" bind:checked={smtpFallback} />
						</div>
						{#if smtpFallback}{@render smtpFields()}{/if}
					</div>
				{/if}
			</div>

			<div class="mt-5 flex flex-wrap items-center gap-3">
				<Button onclick={save} disabled={savingFlag.active}>
					{savingFlag.active ? $t('common.saving') : $t('common.save')}
				</Button>
				<Button variant="outline" onclick={test} disabled={testingFlag.active || !emailSettings?.enabled}>
					{testingFlag.active ? $t('common.sending') : $t('settings.email.sendTest')}
				</Button>
			</div>
		</div>

		<div class="mt-4 rounded-lg border bg-card p-6">
			<div class="flex items-center justify-between gap-4">
				<div>
					<h2 class="text-sm font-semibold"><Label for="rsvp-on" class="cursor-pointer">{$t('settings.email.rsvp.title')}</Label></h2>
					<p class="mt-0.5 text-xs text-muted-foreground">{$t('settings.email.rsvp.subtitle')}</p>
				</div>
				<Switch id="rsvp-on" bind:checked={rsvpOn} />
			</div>

			{#if rsvpOn}
			{#if !rsvpVia}
				<div class="mt-4 space-y-3 rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800">
					<p>{$t('settings.email.rsvp.via.none', { service: service?.name ?? '' })}</p>
					<Button variant="outline" size="sm" class="h-7 text-xs" onclick={() => (smtpFallback = true)}>
						{$t('settings.email.fallback.label')}
					</Button>
				</div>
			{:else}
			<p class="my-4 rounded-md bg-muted px-3 py-2 text-xs text-muted-foreground">
				{#if rsvpVia !== 'mailbox'}
					{$t('settings.email.rsvp.via.service', { service: service?.name ?? '' })}
					{#if isResend}{$t('settings.email.rsvp.fullAccessKey')}{/if}
				{:else if !service}
					{$t('settings.email.rsvp.via.smtp')}
				{:else}
					{$t(ownMailServer ? 'settings.email.rsvp.via.ownServer' : 'settings.email.rsvp.via.fallback', { service: service.name })}
				{/if}
			</p>
			<!-- A webhook service that cannot reach this address has its own notice below. -->
			{#if emailSettings?.rsvp_address && !emailSettings.rsvp_tracking && rsvpVia !== 'webhook'}
				<p class="mb-4 rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800">
					{$t('settings.email.rsvp.notActive')}
				</p>
			{/if}

			<div class="space-y-4">
				<div class="space-y-1.5">
					<Label for="rsvp-address">{$t('settings.email.rsvp.address.label')}</Label>
					<Input id="rsvp-address" type="email" bind:value={rsvpAddress}
						placeholder={rsvpVia === 'mailbox' ? 'rsvp@example.com' : $t('settings.email.rsvp.address.placeholder')} />
					<p class="text-xs text-muted-foreground wrap-anywhere">
						{#if isResend}
							{$t('settings.email.rsvp.address.hint')}
						{:else if rsvpVia === 'webhook'}
							{$t('settings.email.rsvp.address.hintService', { service: service?.name ?? '' })}
						{:else}
							{$t('settings.email.rsvp.address.hintMailbox', { example: `${rsvpParts[0]}+x7k2@${rsvpParts[1] ?? ''}` })}
						{/if}
					</p>
				</div>

				{#if rsvpVia === 'webhook'}
				<div class="space-y-2 rounded-md border p-3">
					<p class="text-xs font-medium">{$t('settings.email.rsvp.inbound.title', { service: service?.name ?? '' })}</p>
					<p class="text-xs text-muted-foreground">
						{$t(inboundSteps[apiProvider], { pattern: `${rsvpParts[0]}\\+.*@${rsvpParts[1] ?? ''}` })}
					</p>
					<Label for="rsvp-inbound-url" class="text-xs font-normal text-muted-foreground">{$t('settings.email.rsvp.inbound.url')}</Label>
					<Input id="rsvp-inbound-url" readonly value={inboundUrl} onfocus={(e) => e.currentTarget.select()} />
					{#if !inboundUrl.startsWith('https://')}
						<p class="rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800">
							{$t('settings.email.rsvp.inbound.notHttps', { service: service?.name ?? '' })}
						</p>
					{/if}
				</div>
				{:else if rsvpVia === 'mailbox'}
				<div class="space-y-3 rounded-md border p-3">
					<p class="text-xs font-medium">{$t('settings.email.rsvp.mailbox.title')}</p>
					<div class="space-y-1.5">
						<Label for="imap-host">{$t('settings.email.rsvp.mailbox.host')}</Label>
						<Input id="imap-host" type="text" placeholder={imapHostHint} bind:value={imapHost} />
					</div>
					<div class="grid gap-3 sm:grid-cols-2">
						<div class="space-y-1.5">
							<Label for="imap-user">{$t('settings.email.rsvp.mailbox.user')}</Label>
							<Input id="imap-user" type="text" autocomplete="off" placeholder={ownMailServer ? '' : smtpUser} bind:value={imapUser} />
						</div>
						<div class="space-y-1.5">
							<Label for="imap-pass">{$t('settings.email.rsvp.mailbox.pass')}</Label>
							<Input id="imap-pass" type="password" autocomplete="new-password" disabled={!imapUser}
								placeholder={imapUser && imapUser.trim() === emailSettings?.rsvp_imap_user && emailSettings.rsvp_imap_pass_set ? $t('common.storedSecretPlaceholder') : ''}
								bind:value={imapPass} />
						</div>
					</div>
					<p class="text-xs text-muted-foreground">
						{#if !ownMailServer}{$t('settings.email.rsvp.mailbox.sameLogin')}{/if}
						{$t('settings.email.rsvp.mailbox.tls')}
					</p>
					{#if emailSettings?.rsvp_address}
						<Button variant="outline" size="sm" class="h-7 text-xs" onclick={checkMailbox} disabled={!mailboxSaved || mailboxFlag.active || savingFlag.active}>
							{mailboxFlag.active ? $t('settings.email.rsvp.webhook.checking') : $t('settings.email.rsvp.mailbox.check')}
						</Button>
						{#if !mailboxSaved}
							<p class="text-xs text-muted-foreground">{$t('settings.email.rsvp.mailbox.saveFirst')}</p>
						{/if}
					{/if}
				</div>
				{:else}
				<div class="space-y-2 rounded-md border p-3">
					<p class="text-xs font-medium">{$t('settings.email.rsvp.webhook.title')}</p>
					{#if emailSettings?.resend_webhook_secret_set && !clearWebhookSecret}
						<p class="text-xs text-muted-foreground">
							{$t('settings.email.rsvp.webhook.connected', { url: emailSettings.rsvp_webhook_url ?? '' })}
						</p>
						<div class="flex flex-wrap items-center gap-2">
							<Button variant="outline" size="sm" class="h-7 text-xs" onclick={setupWebhook}
								disabled={settingUpWebhook || !emailSettings?.resend_api_key_set}>
								{settingUpWebhook ? $t('settings.email.rsvp.webhook.checking') : $t('settings.email.rsvp.webhook.rerun')}
							</Button>
							<Button variant="ghost" size="sm" class="h-7 px-2 text-xs"
								onclick={() => (clearWebhookSecret = true)}>{$t('settings.email.rsvp.webhook.removeSecret')}</Button>
						</div>
					{:else}
						{#if clearWebhookSecret}
							<div class="flex items-center justify-between gap-2">
								<p class="text-xs text-amber-700">{$t('settings.email.rsvp.webhook.clearOnSave')}</p>
								<Button variant="ghost" size="sm" class="h-6 px-2 text-xs"
									onclick={() => (clearWebhookSecret = false)}>{$t('common.undo')}</Button>
							</div>
						{:else}
							<p class="text-xs text-muted-foreground">{$t('settings.email.rsvp.webhook.autoSetupHint')}</p>
							<div class="flex flex-wrap items-center gap-2">
								<Button size="sm" class="h-7 text-xs" onclick={setupWebhook}
									disabled={settingUpWebhook || !emailSettings?.resend_api_key_set}>
									{settingUpWebhook ? $t('settings.email.rsvp.webhook.settingUp') : $t('settings.email.rsvp.webhook.setupButton')}
								</Button>
								<Button variant="ghost" size="sm" class="h-7 px-2 text-xs"
									onclick={() => (showManualWebhook = !showManualWebhook)}>
									{showManualWebhook ? $t('settings.email.rsvp.webhook.hideManual') : $t('settings.email.rsvp.webhook.showManual')}
								</Button>
							</div>
						{/if}
					{/if}

					{#if webhookSetupError}
						<p class="rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-800">
							{webhookSetupError}
						</p>
					{/if}

					{#if showManualWebhook && !clearWebhookSecret}
						<ol class="list-decimal space-y-2 pl-4 text-xs text-muted-foreground">
							<li>{$t('settings.email.rsvp.webhook.manual.step1')}</li>
							<li class="space-y-1">
								<span>{$t('settings.email.rsvp.webhook.manual.endpointLabel')}</span>
								<Input id="rsvp-webhook-url" readonly value={emailSettings?.rsvp_webhook_url ?? ''} />
							</li>
							<li>{$t('settings.email.rsvp.webhook.manual.step3')}</li>
							<li class="space-y-1">
								<span>{$t('settings.email.rsvp.webhook.manual.step4')}</span>
								<Input id="rsvp-webhook-secret" type="password"
									placeholder={emailSettings?.resend_webhook_secret_set ? $t('common.storedSecretPlaceholder') : $t('settings.email.rsvp.webhook.secretPlaceholder')}
									bind:value={webhookSecret} />
							</li>
						</ol>
					{/if}
				</div>
				{/if}
			</div>
			{/if}
			{/if}

			<div class="mt-5">
				<Button onclick={save} disabled={savingFlag.active}>
					{savingFlag.active ? $t('common.saving') : $t('common.save')}
				</Button>
			</div>
		</div>
	</div>
{/if}

{/if}
