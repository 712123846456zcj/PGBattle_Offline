package webhost

// envelopeList 是前端以 "<name>2(...)"（取 .Result / 查 .Error）或手工解构 ({Result,Error}) 调用的 RPC。
//
// 规则（来自 web/front/app/pc-2611-163/main.*.js 模块 81800 的代理工厂）：
//
//	us.prototype[Name]  = ... -> 原样返回 result
//	us.prototype[Name2] = ... -> Xr.Error 抛出，否则返回 Xr.Result
//
// 因此这里列出的方法，result 必须是 {"Result":<payload>,"Error":null}。
// 清单由 main.js 的调用点扫描得到（tools/scripts/envelope_scan.py），可随时重跑核对。
// 注意：把下面的名单贴进 const 前，先跑一遍脚本更新 work/envelope_scan.json。
const envelopeList = `
	acceptfriendrequest agree banplayer beginkraftonidlink blockfriendrequest blockuserlist
	broadcastfollowinginfoforvivoxuserapi buyclanitem buyitem buyyourshopitem cancelfriendrequest
	cancelinvitation canchangeclanname canchangeclantag cancreateclan changeannouncement
	changecharacterequips changeclanbaseinfo changeclanname changeclantag changecommunitylink
	changeequipedcustomlobby changeequipslot changeinviteallow changeisoffline changelastregion
	changememberrole changepartyleader changepartymatchingticket changestreamermode checkagreement
	checkandclaimtutorialreward checkcrossplay checkcustomgamespectatepassword
	checkcustomgamestartable checkfeatureditems checklegacyrewarded checknewseasonpopup
	checkpincode checksecondpassword checkstoresteamdlc checkusernotificationlistbyuser
	claimailmissionreward claimallbingoreward claimallchechinreward claimallfriendinvitereward
	claimallnewbiereward claimallprogressionrewards claimallroulettecumulativereward
	claimbingocountreward claimbingolinereward claimclanmissionreward claimeventcompletionreward
	claimlockedmissionreward claimmissionreward claimnewbiedaymissionreward claimnewbiedayreward
	claimplaytimereward claimpointreward claimprogressionreward claimroulettecumulativereward
	clientlog confirmfeedbackmessageread confirmpurchase confirmrankingseasonresult
	craftunitfrompieces craftworkshopitem createclan createcustomgame creategameoptioncode
	customgame2replyinvite customgame2sendclaninvite customgame2sendinvite declinefriendrequest
	deletecustomgame deletefriend deletejoincache deleteusernotificationlistbyuser
	disableincomingfriendrequests disagreeprivacypolicy disagreetermsofservice disassembleitems
	disassembleworkshopitem dismissclan enableincomingfriendrequests equip equipchromaskin
	equipitem equipitemattachment equipvehicleitem equipvehicleparts exitrumblelobby
	fetchendofmatchplayerplacementview fetchendofmatchview filter forcemovecustomgameplayerslot
	gameoptionload gameoptionsave getabtestgroupbyuser getaccountmemos getaccountpickinfo
	getallcontenderprogressuserstates getallgamewinners getallitemprogressuserstates
	getavailablespecialcraftmetadatadisplays getavailableworkshopoverviewdisplays
	getblockedfriendrequests getblocks getbroonlineservices getbrouserstatesbyaccountid
	getbrouserstatesbynickname getbrouserstatesbyorigin getcareermatchdetailview
	getcareermedalsummaryview getcareersummaryview getcashchargeurl
	getcasualseasonstatssummaryview getcheckcrossplay getclaninventory getclansalesitemdatas
	getclanviewonlogin getcurrentrumblestageinfo getcurrentseasonsummaryview getcurrentstepups
	getcurrenttokenshop getcurrenttournamentmetadata getdisassemblerule getduelsessioninfo
	getesportsstreaminginfo getesportsteaminfo geteventmodeinfo getfeatureditems
	getfeedbackmessages getgcoinexpirationinfo getincomingpendingfriendrequests
	getinitialpickeminfo getinviteallow getisoffline getisreceivememberloginnotificationdisabled
	getjoinedcustomgameid getkakaocashbalance getloggedinweaponmasteryinfo getlongfeatureditems
	getmyprofile getoutgoingpendingfriendrequests getpickabilities getpickemchallenges
	getpickempickcounts getpickemsales getplayercardforaccount getplayercardsformultipleaccounts
	getplayerfriendsviewonlogin getplayeroverview getplayeroverviewforaccountinmatch
	getprofileclandata getrankpointpartytypeswhereplayerparticipated getrankpointseasondetailsview
	getrecentmatchesview getreputationpageview getreputationplayerrecordview getrumblelobbydata
	getsalesitemdynamicdatas getsecondpasswordsessiondata getselectable getselectableitemdescs
	getskindesc getstagedata getstorefeatured getsubitemssummarydata getsuggestedteammatelist
	getsupplybaytabdynamics getsurvivalmasteryinfo getteamdetailinfo getteamsummaries
	getteamsummariesbygameday gettestoption gettutorialuserinfotolobby getugchuballmodes
	getugchubcontestmodes getugchubmode getugchubnewmodes getugchubrecentmodes getuiflags
	getuserclanmissionviewonlogin getuserdata getusermatchinginfo getweeklycouponstatus
	getyourshopevent getyourshopitems grantallacquirablerankedprogressrewards
	grantrankedprogressrewards grantreward joincustomgame joincustomgamewithoutpasswordcheck
	kickclanmember kickuser leaveclan leavecustomgame leaveparty loadgameoptionbycode
	loadsurveystousernotification lockitem makepartylink markincomingrequestsasread marklevel
	markmatchesread markmedalsread marknewfriendsasread marktutorialflagsread
	movecustomgameplayerslot opencrate opencratesmany openskinvoucher
	playinteractionemoteforallfollowers preparepurchase processcompliment processjoinrequest
	progresscontender progressitem putaccountmemo receiveallmissionreward receiveallrewards
	receiveallrewardsintrack receivemissionreward receivereward redeemcode
	redeemcreditforrepurpose refreshrandommission registerentry registerinvalidatedueltimer
	registersecondpassword removeaccountmemo removenewtags removenotimarker reordermemberindex
	reportpingdata repurposeworkshopitem requestpincode requestvivoxjointoken
	requestvivoxlogintoken reregistersecondpassword resignduelsession sellitem
	sendcareeropenprofilelog sendcareeropenstatslog sendcustomgamechattolobby
	sendcustomgamechattoteam senddirectmessage sendfriendrequest sendinvitation
	sendlobbychattoclan sendlobbychattoparty sendreportcustomgamechat sendreportdirectmessage
	sendreportlobbychat sendsocialusersuggestionlog setactionslots setcontenderoption
	setcurrentseasonsurvivortieranimationplayed setdisplaynametagdisabled setfavoritemedals
	setisjointeamdisabled setisreceivefriendsloginnotificationdisabled
	setisreceivememberloginnotificationdisabled setnetcafe setpresence setuiflag
	shufflecustomgameteams specialdisassembleworkshopitem startcustomgame submitroster
	translateugcdescription tryconfirmrumblecrew tryenterrumblelobby unblockuserlist unequip
	unequipchromaskin unequipitem unequipitemattachment unequipvehicleitem unregisterentry
	updatecommunicationprivilege updatecustomgameconfig updatenicknameforconsole updatepingadjust
	updateplatformproviderfriends usebingoticket useclanitem useconsumableitem useemote
	usenicknamechangeticket userouletteticket verifyinvitationcode verifyphonecheckpincode
`

// envelopeMethods 是 envelopeList 的集合形式（小写、去命名空间）。
var envelopeMethods = func() map[string]bool {
	m := make(map[string]bool, 320)
	cur := ""
	for _, r := range envelopeList {
		if r == ' ' || r == '\n' || r == '\t' || r == '\r' {
			if cur != "" {
				m[cur] = true
				cur = ""
			}
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		m[cur] = true
	}
	return m
}()
