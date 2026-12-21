<script lang="ts">
	import { onMount } from 'svelte';
	import { page } from '$app/stores';
	import { Button } from '$lib/components/ui/button';
	import { Input } from '$lib/components/ui/input';
	import { Label } from '$lib/components/ui/label';
	import { t, tr } from '$lib/i18n';

	type AuthStatus = {
		claimed: boolean;
		email_login: boolean;
		providers: string[];
		smtp_configured: boolean;
		demo_mode: boolean;
	};

	let status = $state<AuthStatus | null>(null);
	let email = $state('');
	let password = $state('');
	let submitting = $state(false);
	let loginError = $state('');
	let magicSubmitting = $state(false);
	let magicMessage = $state('');
	let magicError = $state('');
	let magicEmail = $state('');
	// Set by the login form below, or by ?step=totp after a login link or a
	// password reset on an account with two-factor authentication.
	let needsCode = $state($page.url.searchParams.get('step') === 'totp');
	let code = $state('');
	let verifying = $state(false);
	let codeInput = $state<HTMLInputElement | null>(null);
	// Deferred: on a full page load (?step=totp) SvelteKit resets the focus after
	// mounting, which would undo an immediate focus() or an autofocus attribute.
	$effect(() => {
		const el = codeInput;
		if (!el) return;
		const timer = setTimeout(() => el.focus());
		return () => clearTimeout(timer);
	});

	const oauthErrorMessages = $derived<Record<string, string>>({
		state: $t('auth.login.oauth.state'),
		denied: $t('auth.login.oauth.denied'),
		oauth: $t('auth.login.oauth.oauth'),
		userinfo: $t('auth.login.oauth.userinfo'),
		no_account: $t('auth.login.oauth.noAccount'),
		archived: $t('auth.login.oauth.archived'),
		session: $t('auth.login.oauth.session'),
		link: $t('auth.login.oauth.link')
	});

	const errorKey = $derived($page.url.searchParams.get('error') ?? '');
	const oauthError = $derived(errorKey ? (oauthErrorMessages[errorKey] ?? $t('auth.login.error.generic')) : '');

	onMount(async () => {
		const res = await fetch('/v1/auth/status');
		if (res.ok) {
			status = await res.json();
			if (!status?.claimed) {
				window.location.href = '/admin/claim';
				return;
			}
			if (status?.demo_mode) {
				window.location.href = '/v1/demo/enter';
			}
		}
	});

	async function loginEmail(e: SubmitEvent) {
		e.preventDefault();
		submitting = true;
		loginError = '';
		try {
			const res = await fetch('/v1/auth/login/email', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ email: email.trim().toLowerCase(), password })
			});
			if (res.ok) {
				const data = await res.json().catch(() => ({}));
				if (data.totp_required) {
					password = '';
					needsCode = true;
				} else {
					window.location.href = '/admin';
				}
			} else {
				const data = await res.json().catch(() => ({}));
				loginError = data.error || tr('auth.login.error.loginFailed');
			}
		} finally {
			submitting = false;
		}
	}

	function backToSignIn() {
		needsCode = false;
		code = '';
		loginError = '';
	}

	async function verifyCode(e: SubmitEvent) {
		e.preventDefault();
		verifying = true;
		loginError = '';
		try {
			const res = await fetch('/v1/auth/totp/verify', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ code })
			});
			if (res.ok) {
				window.location.href = '/admin';
			} else if (res.status === 401) {
				backToSignIn();
				loginError = tr('auth.totp.expired');
			} else if (res.status === 429) {
				loginError = tr('auth.totp.tooMany');
			} else if (res.status === 400) {
				loginError = tr('auth.totp.wrongCode');
			} else {
				loginError = tr('auth.login.error.loginFailed');
			}
		} catch {
			loginError = tr('auth.login.error.loginFailed');
		} finally {
			verifying = false;
		}
	}

	const isValidEmail = (e: string) => /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(e);

	async function sendMagicLink() {
		const addr = magicEmail.trim().toLowerCase();
		// Require a valid address up front — otherwise the request silently no-ops (the
		// endpoint returns the same generic message), which looks like nothing happened.
		if (!isValidEmail(addr)) {
			magicError = tr('auth.login.magicInvalidEmail');
			return;
		}
		magicError = '';
		magicSubmitting = true;
		loginError = '';
		try {
			const res = await fetch('/v1/auth/magic-link/request', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ email: addr })
			});
			const data = await res.json().catch(() => ({}));
			magicMessage = data.message || tr('auth.login.magicDefaultMessage');
		} catch {
			magicMessage = tr('auth.login.magicDefaultMessage');
		} finally {
			magicSubmitting = false;
		}
	}

	const showGoogle = $derived(status?.providers?.includes('google') ?? false);
	const showMicrosoft = $derived(status?.providers?.includes('microsoft') ?? false);
	const showEmail = $derived(status?.email_login ?? false);
	const showForgot = $derived(status?.smtp_configured ?? false);
	const showMagic = $derived(status?.smtp_configured ?? false);
	const showDivider = $derived((showGoogle || showMicrosoft) && showEmail);
</script>

<svelte:head><title>{$t('auth.login.headTitle')}</title></svelte:head>

<div class="flex min-h-screen items-center justify-center bg-muted/30 p-6">
	<div class="w-full max-w-sm">
		<div class="mb-8 text-center">
			<div class="mb-3 flex justify-center">
				<svg viewBox="0 0 27 31" width="36" xmlns="http://www.w3.org/2000/svg">
					<path fill="#60a5fa" d="m 3.043653,30.614292 c -1.04707,-0.32444 -1.94939,-1.09611 -2.51053002,-2.14706 l -0.28493,-0.53364 -0.0338,-10.26902 c -0.0333,-10.1001 -0.0296,-10.28026 0.22157,-10.95165 C 0.93698298,5.3738426 2.254043,4.3160626 3.592343,4.1779326 l 0.66734,-0.069 0.0442,1.54722 c 0.0411,1.4322294 0.069,1.5846294 0.37758,2.0507194 0.43775,0.66128 1.06374,1.03377 1.8697695,1.11256 0.83411,0.0815 1.60889,-0.30288 2.1454309,-1.06449 0.35775,-0.50781 0.37448,-0.59108 0.41656,-2.0715194 l 0.0439,-1.54245 h 4.3226446 4.32263 l 0.0491,1.45985 c 0.0578,1.7152194 0.26715,2.2526994 1.10313,2.8320394 0.44147,0.30594 0.6462,0.36331 1.30282,0.36509 0.6673,0.002 0.85479,-0.0513 1.30717,-0.3706 0.83953,-0.59252 1.03808,-1.10942 1.09117,-2.8410394 l 0.0452,-1.47436 0.61114,0.0588 c 0.88513,0.085 1.92322,0.66148 2.52855,1.40407 0.98071,1.2030494 0.9433,0.7026404 0.90509,12.1120594 l -0.0339,10.12241 -0.34547,0.70339 c -0.37943,0.77247 -1.03179,1.43013 -1.85424,1.86928 l -0.53363,0.28492 -10.31215,0.0218 c -5.6716955,0.0121 -10.451945,-0.0215 -10.622765,-0.0745 z M 5.994413,7.609932 C 5.466163,7.302262 5.404273,6.907952 5.404273,3.8497926 v -2.91273 l 0.36045,-0.38587 c 0.39686,-0.42484 0.9678395,-0.51125 1.5687795,-0.23743 0.6263,0.28536 0.67987,0.58051 0.67987,3.7459 V 6.972402 l -0.36047,0.38586 c -0.29807,0.31911 -0.45393,0.38521 -0.90075,0.3821 -0.29716,-0.002 -0.6381595,-0.0608 -0.7577395,-0.13043 z m 13.312785,-0.25167 -0.36045,-0.38586 V 4.0596626 c 0,-3.08584 0.0628,-3.47128 0.61433,-3.76641 0.31968,-0.17109 0.91477,-0.16181 1.3149,0.0204 0.62629,0.28536 0.67987,0.58051 0.67987,3.74591 V 6.972292 l -0.36046,0.38587 c -0.30429,0.32575 -0.45138,0.38587 -0.9441,0.38587 -0.4927,0 -0.6398,-0.0601 -0.94409,-0.38587 z"/>
					<path fill="#ffffff" d="M 13.529898,23.489202 c 0.41676,-0.42858 2.30921,-2.34577 4.20548,-4.26044 3.89443,-3.93222 3.79896,-3.77881 2.93494,-4.71617 -0.86333,-0.9366 -0.70987,-1.03489 -4.7574,3.04728 -2.01816,2.03542 -3.63135,3.56753 -3.70704,3.52074 -0.0737,-0.0455 -0.86549,-0.83379 -1.759495,-1.7516 -1.7365396,-1.78282 -2.1646795,-2.10404 -2.5380305,-1.90423 -0.40259,0.21546 -1.13741,1.12099 -1.13741,1.40162 0,0.18848 0.79327,1.06899 2.5741409,2.85723 3.0861346,3.09893 2.9741146,3.05059 4.1848146,1.80557 z"/>
				</svg>
			</div>
			<h1 class="text-xl font-semibold tracking-tight">{needsCode ? $t('auth.totp.title') : $t('auth.login.title')}</h1>
		</div>

		{#if oauthError}
			<div class="mb-4 rounded-md bg-destructive/10 px-3 py-2 text-sm text-destructive">{oauthError}</div>
		{/if}
		{#if loginError}
			<div class="mb-4 rounded-md bg-destructive/10 px-3 py-2 text-sm text-destructive">{loginError}</div>
		{/if}

		{#if needsCode}
			<form onsubmit={verifyCode} class="space-y-4">
				<p class="text-center text-sm text-muted-foreground">{$t('auth.totp.hint')}</p>
				<div class="space-y-1.5">
					<Label for="code">{$t('auth.totp.code')}</Label>
					<Input id="code" autocomplete="one-time-code" autocapitalize="characters" bind:ref={codeInput} bind:value={code} required />
				</div>
				<Button type="submit" class="h-11 w-full" disabled={verifying}>
					{verifying ? $t('auth.login.submitting') : $t('auth.login.submit')}
				</Button>
				<Button type="button" variant="ghost" class="w-full" onclick={backToSignIn}>{$t('auth.totp.back')}</Button>
			</form>
		{:else if status === null || status.demo_mode}
			<div class="text-center text-sm text-muted-foreground">
				{status?.demo_mode ? $t('auth.login.enteringDemo') : $t('auth.login.loading')}
			</div>
		{:else}
			{#if showGoogle}
				<Button variant="outline" class="h-11 w-full" onclick={() => window.location.href = '/v1/auth/login'}>
					<svg width="16" height="16" viewBox="0 0 48 48" aria-hidden="true" class="mr-2">
						<path fill="#EA4335" d="M24 9.5c3.54 0 6.71 1.22 9.21 3.6l6.85-6.85C35.9 2.38 30.47 0 24 0 14.62 0 6.51 5.38 2.56 13.22l7.98 6.19C12.43 13.72 17.74 9.5 24 9.5z"/>
						<path fill="#4285F4" d="M46.98 24.55c0-1.57-.15-3.09-.38-4.55H24v9.02h12.94c-.58 2.96-2.26 5.48-4.78 7.18l7.73 6c4.51-4.18 7.09-10.36 7.09-17.65z"/>
						<path fill="#FBBC05" d="M10.53 28.59c-.48-1.45-.76-2.99-.76-4.59s.27-3.14.76-4.59l-7.98-6.19C.92 16.46 0 20.12 0 24c0 3.88.92 7.54 2.56 10.78l7.97-6.19z"/>
						<path fill="#34A853" d="M24 48c6.48 0 11.93-2.13 15.89-5.81l-7.73-6c-2.18 1.48-4.97 2.29-8.16 2.29-6.26 0-11.57-4.22-13.47-9.91l-7.98 6.19C6.51 42.62 14.62 48 24 48z"/>
					</svg>
					{$t('auth.login.google')}
				</Button>
			{/if}

			{#if showMicrosoft}
				<Button variant="outline" class="h-11 w-full {showGoogle ? 'mt-3' : ''}" onclick={() => window.location.href = '/v1/auth/microsoft/login'}>
					<svg width="16" height="16" viewBox="0 0 23 23" aria-hidden="true" class="mr-2">
						<path fill="#F25022" d="M1 1h10v10H1z"/>
						<path fill="#7FBA00" d="M12 1h10v10H12z"/>
						<path fill="#00A4EF" d="M1 12h10v10H1z"/>
						<path fill="#FFB900" d="M12 12h10v10H12z"/>
					</svg>
					{$t('auth.login.microsoft')}
				</Button>
			{/if}

			{#if showDivider}
				<div class="my-4 flex items-center gap-3 text-xs text-muted-foreground">
					<div class="h-px flex-1 bg-border"></div>
					{$t('common.or')}
					<div class="h-px flex-1 bg-border"></div>
				</div>
			{/if}

			{#if showEmail}
				<form onsubmit={loginEmail} class="space-y-4">
					<div class="space-y-1.5">
						<Label for="email">{$t('auth.login.email')}</Label>
						<Input id="email" type="email" autocomplete="email" bind:value={email} required />
					</div>
					<div class="space-y-1.5">
						<div class="flex items-center justify-between">
							<Label for="password">{$t('auth.login.password')}</Label>
							{#if showForgot}
								<a href="/admin/forgot-password" class="text-xs text-muted-foreground hover:underline">{$t('auth.login.forgotPassword')}</a>
							{/if}
						</div>
						<Input id="password" type="password" autocomplete="current-password" bind:value={password} required />
					</div>
					<Button type="submit" class="h-11 w-full" disabled={submitting}>
						{submitting ? $t('auth.login.submitting') : $t('auth.login.submit')}
					</Button>
				</form>
			{/if}

			{#if showMagic}
				{#if showGoogle || showMicrosoft || showEmail}
					<div class="my-4 flex items-center gap-3 text-xs text-muted-foreground">
						<div class="h-px flex-1 bg-border"></div>
						{$t('common.or')}
						<div class="h-px flex-1 bg-border"></div>
					</div>
				{/if}
				{#if magicMessage}
					<div class="rounded-md bg-green-50 px-3 py-2.5 text-sm text-green-700">{magicMessage}</div>
				{:else}
					<form onsubmit={(e) => { e.preventDefault(); sendMagicLink(); }} class="space-y-3">
						<div class="space-y-1.5">
							<Label for="magic-email">{$t('auth.login.magicEmail')}</Label>
							<Input id="magic-email" type="email" autocomplete="email" placeholder={$t('auth.login.magicPlaceholder')}
								bind:value={magicEmail} oninput={() => (magicError = '')} aria-invalid={magicError ? 'true' : undefined} />
							{#if magicError}
								<p class="text-xs text-destructive">{magicError}</p>
							{/if}
						</div>
						<Button type="submit" variant="outline" class="h-11 w-full" disabled={magicSubmitting}>
							{magicSubmitting ? $t('auth.login.magicSending') : $t('auth.login.magicSubmit')}
						</Button>
						<p class="text-center text-xs text-muted-foreground">{$t('auth.login.magicHint')}</p>
					</form>
				{/if}
			{/if}

			{#if !showGoogle && !showMicrosoft && !showEmail && !showMagic}
				<p class="text-center text-sm text-muted-foreground">{$t('auth.login.noMethods')}</p>
			{/if}
		{/if}
	</div>
</div>
